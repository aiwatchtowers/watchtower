import ChatUI
import ChatWire
import GRDB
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
        XCTAssertEqual(second.composer.followedKey, try key(turn), "it follows the send all the same")
        apply(center, turn)
        try await pollBounded({ second.composer.hold == nil }, "applied")
        XCTAssertNil(bubble(second))
    }

    /// The same words sent twice, the first applied before its row shows: that row is not the second send's.
    func testTheFirstSendsLateRowLeavesTheSecondsBubble() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let made = try await openedWatchman(center)
        let first = try await send(made, sentText)
        apply(center, first)
        try await pollBounded({ !made.composer.isSending }, "applied")
        let turn = try await send(made, sentText)
        made.setVisible(false)
        let second = try await reopened(center)
        XCTAssertEqual(bubble(second)?.turn.clientKey, try key(turn))
        try await land(center, 4, on: second)
        XCTAssertEqual(bubble(second)?.turn.clientKey, try key(turn), "the first message's row")
        apply(center, turn, message: 5)
        try await pollBounded({ second.composer.hold == nil }, "applied")
        try await land(center, 5, on: second)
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
    private func relaunched(
        _ copy: ChatOfflineCopy, text: String? = nil, files: [ChatOutgoingSend.File] = []
    ) throws -> ChatsCenter {
        let text = text ?? sentText
        try copy.saveOutgoing(ChatOutgoingSend(
            clientKey: "k1", conversationID: Self.chat, mode: "send", messageID: nil, text: text, draftText: text,
            quotes: [], files: files, createdAt: ChatFixture.now, tune: true
        ))
        let sleeper: TickSleeper = sleeper
        let center = ChatsCenter(sender: recorder.sender, copy: copy, now: { ChatFixture.now }, sleep: { try await sleeper.sleep($0) })
        var queued = ChatsSnapshot()
        queued.queued = ["q1": QueuedChatAction(kind: .tuneTurn, params: try TuneTurnParams(
            conversationID: Self.chat, text: text, clientKey: "k1").wireParams())]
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

    /// The pills as the composer's tray draws them.
    private func chips(_ center: ChatsCenter, _ session: InboxTuneSession) -> [ChatAttachmentChipContent] {
        guard let files = ChatConversationView.draftFiles(
            session.shownFiles, waiting: session.waitingFiles, center: center, conversation: Self.chat
        ) else { return [] }
        return AttachmentChipsView(attachments: files.attachments, onRemove: files.onRemove, onRetry: files.onRetry,
                                   progress: files.progress).chips
    }

    /// Sends notes.md with no text, its upload answered, and stages later.md meanwhile; returns the turn's index.
    private func sendAFileAlone(_ center: ChatsCenter, _ uploads: @escaping () -> [ChatAttachmentUploadPayload]) async throws
        -> (session: InboxTuneSession, turn: Int) {
        let made = try await openedWatchman(center)
        XCTAssertNil(center.attach(data: Data("notes".utf8), fileName: "notes.md", conversation: Self.chat))
        made.composer.hasShellAttachments = true
        made.send()
        try await pollBounded({ uploads().count == 1 }, "upload sent")
        XCTAssertEqual(chips(center, made).map(\.name), ["notes.md"], "no bubble shows it: the tray does")
        var echo = try XCTUnwrap(uploads().first)
        echo.status = .applied
        echo.attachmentID = 501
        center.sending.receiveUpload(echo)
        try await pollBounded({ self.turns == 1 }, "tune_turn sent")
        XCTAssertNil(center.attach(data: Data("later".utf8), fileName: "later.md", conversation: Self.chat))
        return (made, try sentIndex(.tuneTurn))
    }

    /// notes.md waits in the tray and cannot be taken out; later.md, staged since, can.
    private func assertWaiting(_ center: ChatsCenter, _ session: InboxTuneSession, _ line: UInt = #line) {
        XCTAssertEqual(chips(center, session).map(\.name), ["notes.md", "later.md"], line: line)
        XCTAssertEqual(chips(center, session).map(\.removeDisabled), [true, false], line: line)
        chips(center, session).first?.onRemove?()
        XCTAssertEqual(center.drafts.draft(Self.chat).attachments.count, 2, "a press takes nothing out", line: line)
        XCTAssertFalse(session.composer.canSend, line: line)
        XCTAssertNil(bubble(session), line: line)
    }

    func testFilesAloneWaitInTheTrayUntilApplied() async throws {
        var uploads: [ChatAttachmentUploadPayload] = []
        let center = ChatFixture.center(recorder, sleeper: sleeper, uploads: ChatUploads { payload, _ in uploads.append(payload) })
        let (made, turn) = try await sendAFileAlone(center) { uploads }
        assertWaiting(center, made)
        apply(center, turn)
        try await pollBounded({ !made.composer.isSending }, "applied")
        XCTAssertEqual(chips(center, made).map(\.name), ["later.md"], "gone with its message")
        XCTAssertEqual(chips(center, made).map(\.removeDisabled), [false])
    }

    func testRefusedFilesAloneAreEditableAgain() async throws {
        var uploads: [ChatAttachmentUploadPayload] = []
        let center = ChatFixture.center(recorder, sleeper: sleeper, uploads: ChatUploads { payload, _ in uploads.append(payload) })
        let (made, turn) = try await sendAFileAlone(center) { uploads }
        assertWaiting(center, made)
        refuse(center, turn, .conversationBusy, busyLine)
        try await pollBounded({ !made.composer.isSending }, "refused")
        XCTAssertEqual(chips(center, made).map(\.name), ["notes.md", "later.md"], "each once")
        XCTAssertEqual(chips(center, made).map(\.removeDisabled), [false, false])
        chips(center, made).first?.onRemove?()
        XCTAssertEqual(chips(center, made).map(\.name), ["later.md"])
    }

    func testFilesAloneWaitInTheReopenedChatsTray() async throws {
        var uploads: [ChatAttachmentUploadPayload] = []
        let center = ChatFixture.center(recorder, sleeper: sleeper, uploads: ChatUploads { payload, _ in uploads.append(payload) })
        let (made, turn) = try await sendAFileAlone(center) { uploads }
        made.setVisible(false)
        let second = try await reopened(center)
        XCTAssertNotNil(second.composer.hold)
        assertWaiting(center, second)
        apply(center, turn)
        try await pollBounded({ second.composer.hold == nil }, "applied")
        XCTAssertEqual(chips(center, second).map(\.name), ["later.md"])
        XCTAssertEqual(chips(center, second).map(\.removeDisabled), [false])
    }

    /// The next run gave the kept pill a fresh id: its path names it as the recovered send's.
    private func relaunchedWithAFile(_ copy: ChatOfflineCopy, text: String) throws -> ChatsCenter {
        let plain = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString + ".md")
        try Data("notes".utf8).write(to: plain)
        addTeardownBlock { try? FileManager.default.removeItem(at: plain) }
        let file = ChatOutgoingSend.File(id: "f1", name: "notes.md", mime: "text/markdown", size: 5, path: plain.path)
        try copy.saveDraftFiles([file], conversation: Self.chat)
        let center = try relaunched(copy, text: text, files: [file])
        XCTAssertNotEqual(center.drafts.draft(Self.chat).attachments.first?.id, "f1", "a fresh id")
        XCTAssertNil(center.attach(data: Data("later".utf8), fileName: "later.md", conversation: Self.chat))
        return center
    }

    private func refuseRecovered(_ center: ChatsCenter) {
        var refused = center.snapshot
        refused.queued = [:]
        refused.failures = ["q1": ChatActionFailure(reason: .conversationBusy, message: busyLine)]
        center.apply(refused)
    }

    func testFilesAloneWaitInTheTrayAfterARelaunch() async throws {
        let refused = try relaunchedWithAFile(try ChatOfflineCopy(path: nil), text: "")
        let made = try await reopened(refused)
        XCTAssertNotNil(made.composer.hold)
        assertWaiting(refused, made)
        refuseRecovered(refused)
        XCTAssertEqual(chips(refused, made).map(\.name), ["notes.md", "later.md"], "refused: each once")
        XCTAssertEqual(chips(refused, made).map(\.removeDisabled), [false, false])

        let applied = try relaunchedWithAFile(try ChatOfflineCopy(path: nil), text: "")
        let second = try await reopened(applied)
        assertWaiting(applied, second)
        var echo = ActionRequestPayload(id: "q1", kind: .tuneTurn, entityID: nil, createdAt: ChatFixture.now)
        echo.status = .applied
        applied.receiveApplied(echo)
        XCTAssertEqual(chips(applied, second).map(\.name), ["later.md"], "applied: gone")
    }

    func testARelaunchHidesTheFilesOfAMessageWithText() async throws {
        let center = try relaunchedWithAFile(try ChatOfflineCopy(path: nil), text: sentText)
        let made = try await reopened(center)
        XCTAssertEqual(bubble(made)?.turn.text, sentText)
        XCTAssertEqual(chips(center, made).map(\.name), ["later.md"])
        refuseRecovered(center)
        XCTAssertEqual(chips(center, made).map(\.name), ["notes.md", "later.md"])
        XCTAssertEqual(made.composer.typedDraft, sentText)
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

// MARK: - A message the Mac took while a turn runs

extension WatchmanSendTests {
    private static let later = "Then cut the tag"
    private static let otherPhone = "PHONE-0000-4000-8000-000000000002"
    private static let gone = "Watchman couldn't start this message: a file is gone."

    private func entry(
        _ turnID: String, _ text: String = later, by device: String = WatchmanSendTests.phone, error: String = ""
    ) -> TuneFeed.Taken {
        TuneFeed.Taken(turnID: turnID, text: text, createdAt: ChatFixture.now, startedBy: device, error: error)
    }

    /// The Mac's record while a turn runs, with what it has taken.
    private func busy(_ taken: [TuneFeed.Taken], messages: [ChatFeed.Message] = messages(), checking: Bool = false) -> TuneFeed {
        Self.record(messages: messages, running: true, taken: taken, checking: checking)
    }

    private func waiting(_ session: InboxTuneSession) -> [ChatFeedWaiting] {
        session.feedContext(openURL: { _ in }, copy: { _ in }).waiting
    }

    /// Every bubble and row of `text` the feed draws now.
    private func drawn(_ text: String, _ session: InboxTuneSession) -> Int {
        let context = session.feedContext(openURL: { _ in }, copy: { _ in })
        return context.waiting.filter { $0.text == text }.count + (context.provisional?.turn.text == text ? 1 : 0)
            + session.conversation.messages.filter { $0.role == "user" && $0.text == text }.count
    }

    private var cancels: [TuneCancelParams] {
        get throws { try recorder.params(TuneCancelParams.self) }
    }

    /// Sends `text` while a turn runs and answers that the Mac took it; returns its turn id.
    private func sendTaken(_ center: ChatsCenter, _ session: InboxTuneSession, _ text: String = later) async throws -> String {
        let turn = try await send(session, text)
        let id = "hub-" + (try key(turn))
        takenEcho(center, turn, id)
        try await pollBounded({ !session.composer.isSending }, "applied")
        session.keepDraft()
        return id
    }

    private func takenEcho(_ center: ChatsCenter, _ turn: Int, _ id: String) {
        center.receiveApplied(applied(turn, .tuneTurn, [
            "owner_message_id": .integer(0), "turn_id": .string(id), "already": .bool(false)
        ]))
    }

    private func answerCancel(_ center: ChatsCenter, already: Bool) throws {
        center.receiveApplied(applied(try sentIndex(.tuneCancel), .tuneCancel, ["already": .bool(already)]))
    }

    private func cancelSent(_ count: Int) async throws {
        try await pollBounded({ ((try? self.cancels.count) ?? 0) >= count }, "tune_cancel \(count) sent")
    }

    /// The next run of the app over the same copy, with no send on its way.
    private func nextRun(_ copy: ChatOfflineCopy) -> ChatsCenter {
        let sleeper: TickSleeper = sleeper
        let next = ChatsCenter(sender: recorder.sender, copy: copy, now: { ChatFixture.now }, sleep: { try await sleeper.sleep($0) })
        next.taken.deviceID = Self.phone
        return next
    }

    private func opened(_ record: TuneFeed) async throws -> (ChatsCenter, InboxTuneSession) {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        center.taken.deviceID = Self.phone // As the hub session names this phone.
        return (center, try await openedWatchman(center, record))
    }

    private func takeBack(_ session: InboxTuneSession) throws {
        try XCTUnwrap(waiting(session).first?.action, "Take back shows").run()
    }

    // MARK: One bubble

    func testOneBubbleFromSendToRow() async throws {
        let (center, made) = try await opened(busy([]))
        let turn = try await send(made, Self.later)
        XCTAssertEqual(drawn(Self.later, made), 1, "on its way")
        let id = "hub-" + (try key(turn))
        publish(center, busy([entry(id)]))
        XCTAssertEqual(drawn(Self.later, made), 1, "the Mac's record names it before its answer came")
        XCTAssertNil(waiting(made).first?.action, "no Take back before the answer")
        takenEcho(center, turn, id)
        try await pollBounded({ !made.composer.isSending }, "applied")
        XCTAssertEqual(drawn(Self.later, made), 1, "taken")
        XCTAssertEqual(waiting(made).map(\.id), [id])
        XCTAssertEqual(waiting(made).first?.action?.title, WatchmanPhoneText.takeBack)

        let rows = Self.messages() + [ChatFixture.message(4, "user", Self.later)]
        publish(center, busy([], messages: rows))
        XCTAssertEqual(drawn(Self.later, made), 1, "its turn started: the row is not on screen yet")
        XCTAssertNil(waiting(made).first?.action)
        try await pollBounded({ made.conversation.messages.count == 3 }, "the row shows")
        XCTAssertEqual(drawn(Self.later, made), 1, "the row alone")
    }

    func testAppliedWithoutAMessageIDKeepsTheBubble() async throws {
        let (center, made) = try await opened(busy([]))
        let id = try await sendTaken(center, made)
        XCTAssertEqual(waiting(made).map(\.id), [id], "the record does not name it yet")
        XCTAssertEqual(drawn(Self.later, made), 1)
        publish(center, busy([], messages: Self.messages() + [ChatFixture.message(4, "user", "Something else")]))
        XCTAssertEqual(drawn(Self.later, made), 1, "another row is not it")
        XCTAssertEqual(made.composer.draft, "")
    }

    func testReceivedFromEchoAppliedAndTaken() async throws {
        let (center, made) = try await opened(busy([]))
        let caption = {
            let context = made.feedContext(openURL: { _ in }, copy: { _ in })
            return context.waiting.first?.caption ?? context.provisional?.caption
        }
        let turn = try await send(made, Self.later)
        XCTAssertEqual(caption(), ChatProvisionalTurn.sendingLine)
        queue(center, turn, echo: .received)
        XCTAssertEqual(caption(), ChatProvisionalTurn.receivedLine, "the echo")
        let id = "hub-" + (try key(turn))
        takenEcho(center, turn, id)
        try await pollBounded({ !made.composer.isSending }, "applied")
        XCTAssertEqual(caption(), ChatProvisionalTurn.receivedLine, "the answer")
        XCTAssertEqual(waiting(made).count, 1)
        publish(center, busy([entry(id)]))
        XCTAssertEqual(caption(), ChatProvisionalTurn.receivedLine, "the record")
        XCTAssertEqual(waiting(made).count, 1)
    }

    // MARK: Leaving, a relaunch, another phone

    func testLeavingOrRelaunchKeepsATakenMessage() async throws {
        let (center, made) = try await opened(busy([]))
        let id = try await sendTaken(center, made)
        XCTAssertTrue(try center.copy.outgoing().sends.isEmpty, "the Mac has it")
        made.setVisible(false)
        XCTAssertTrue(try cancels.isEmpty, "leaving takes nothing back")
        let second = try await reopened(center)
        XCTAssertEqual(waiting(second).map(\.id), [id], "the chat opened again")
        XCTAssertEqual(second.composer.draft, "")
        second.setVisible(false)

        let next = nextRun(center.copy)
        next.apply(ChatsSnapshot())
        let third = try await reopened(next)
        XCTAssertEqual(waiting(third).map(\.text), [Self.later], "a relaunch, before the Mac's first record")
        publish(next, busy([entry(id)]))
        XCTAssertEqual(waiting(third).map(\.id), [id])
        XCTAssertNotNil(waiting(third).first?.action, "it is still this phone's to take back")
        XCTAssertEqual(third.composer.draft, "")
        XCTAssertTrue(try cancels.isEmpty)
    }

    func testAnotherPhoneShowsButDoesNotTakeTheText() async throws {
        let (center, made) = try await opened(busy([entry("hub-other", by: Self.otherPhone)]))
        XCTAssertEqual(waiting(made).map(\.text), [Self.later])
        XCTAssertEqual(waiting(made).first?.caption, ChatProvisionalTurn.receivedLine)
        XCTAssertNil(waiting(made).first?.action, "no Take back for another phone's message")
        publish(center, busy([entry("hub-other", by: Self.otherPhone, error: "couldn't start")]))
        XCTAssertTrue(waiting(made).isEmpty)
        XCTAssertEqual(made.composer.draft, "", "its text is not this phone's")
        XCTAssertNil(made.notice)
        XCTAssertTrue(try cancels.isEmpty, "nor is its row")
    }

    // MARK: The message could not start

    func testLateFailureComesBackOnce() async throws {
        let (center, made) = try await opened(busy([]))
        let id = try await sendTaken(center, made)
        type(made, "typed since")
        publish(center, busy([entry(id, error: "a file is gone")]))
        XCTAssertEqual(made.composer.draft, Self.later + "\n\ntyped since", "ahead of what was typed")
        XCTAssertEqual(made.notice, Self.gone + " " + WatchmanPhoneText.attachAgain)
        XCTAssertTrue(waiting(made).isEmpty, "the bubble is gone")
        XCTAssertEqual(drawn(Self.later, made), 0)
        try await cancelSent(1)
        XCTAssertEqual(try cancels.map(\.turnID), [id], "the phone has the text: the Mac deletes its row")
        XCTAssertNil(try cancels.first?.waiting, "no Take back: the row had failed")
        try answerCancel(center, already: false)
        publish(center, Self.record(taken: []))
        XCTAssertEqual(made.composer.draft, Self.later + "\n\ntyped since")
        XCTAssertEqual(try cancels.count, 1)
    }

    func testLateFailureRepeatsWithoutADuplicate() async throws {
        let (center, made) = try await opened(busy([]))
        let id = try await sendTaken(center, made)
        let failed = busy([entry(id, error: "couldn't start")])
        publish(center, failed)
        XCTAssertEqual(made.composer.draft, Self.later)
        // The Mac closed before it heard the delete: its record says so again and again.
        publish(center, Self.record(messages: Self.messages(replyStatus: "partial"), taken: failed.taken))
        publish(center, failed)
        XCTAssertEqual(made.composer.draft, Self.later, "once")
        try await cancelSent(1)

        // Killed before the row was deleted: the next run has no field text, and the record repeats.
        made.setVisible(false)
        let next = nextRun(center.copy)
        publish(next, failed)
        XCTAssertEqual(next.drafts.draft(Self.chat).text, Self.later, "the memory-only draft gets it back, once")
        publish(next, busy([entry(id, error: "couldn't start")], messages: Self.messages(replyStatus: "partial")))
        XCTAssertEqual(next.drafts.draft(Self.chat).text, Self.later)
        try await cancelSent(2)
        XCTAssertEqual(try cancels.last?.turnID, id)

        // Sent again, or cleared, it never comes back.
        next.drafts.update(Self.chat) { $0.text = "" }
        publish(next, failed)
        XCTAssertEqual(next.drafts.draft(Self.chat).text, "")
        let last = nextRun(center.copy)
        publish(last, failed)
        XCTAssertEqual(last.drafts.draft(Self.chat).text, "", "nor after one more relaunch")
    }

    /// A send that already carries the returned text was on its way when the app was killed: its restore is the one copy.
    func testLateFailureNeverDoublesARecoveredSend() async throws {
        let (center, made) = try await opened(busy([]))
        let id = try await sendTaken(center, made)
        publish(center, busy([entry(id, error: "couldn't start")]))
        made.setVisible(false)
        let second = try await reopened(center)
        let turn = try await send(second, Self.later + "\n\nand more")
        second.setVisible(false)
        let next = nextRun(center.copy)
        queue(next, turn, echo: nil)
        publish(next, busy([entry(id, error: "couldn't start")]))
        XCTAssertEqual(next.drafts.draft(Self.chat).text, "", "on its way, inside the send")
        var refused = next.snapshot
        refused.queued = [:]
        refused.failures = [RecordingChatSender.actionID(turn): ChatActionFailure(reason: .conversationBusy, message: busyLine)]
        next.apply(refused)
        XCTAssertEqual(next.drafts.draft(Self.chat).text, Self.later + "\n\nand more")
    }

    /// Two messages failed, the newer one's words hold the older one's: both are the owner's again, in their order.
    func testTwoReturnsAfterARelaunchBothReachTheField() async throws {
        for (older, newer) in [("yes", "yes, push it"), ("yes", "yes")] {
            recorder = RecordingChatSender()
            let copy = ChatOfflineCopy.inMemory()
            try copy.saveTaken(keptRow("hub-1", older, state: .owed))
            try copy.saveTaken(keptRow("hub-2", newer, state: .owed, after: 60))
            let next = nextRun(copy)
            let failed = busy([entry("hub-1", older, error: "couldn't start"), entry("hub-2", newer, error: "couldn't start")])
            publish(next, failed)
            XCTAssertEqual(next.drafts.draft(Self.chat).text, older + "\n\n" + newer)
            try await cancelSent(2)
            XCTAssertEqual(Set(try cancels.map(\.turnID)), ["hub-1", "hub-2"], "deleted on the Mac only with both in the field")
            publish(next, failed)
            XCTAssertEqual(next.drafts.draft(Self.chat).text, older + "\n\n" + newer, "once")
        }
    }

    func testAReturnIsNotTakenForWordsOfTheField() async throws {
        let copy = ChatOfflineCopy.inMemory()
        try copy.saveTaken(keptRow("hub-1", "ok", state: .owed))
        let next = nextRun(copy)
        next.drafts.update(Self.chat) { $0.text = "look" }
        next.apply(ChatsSnapshot())
        XCTAssertEqual(next.drafts.draft(Self.chat).text, "ok\n\nlook")
    }

    /// Another message with the same words in it went before the return reached the field: the return is still owed.
    func testAnUnrelatedSendDoesNotUseAReturn() async throws {
        let copy = ChatOfflineCopy.inMemory()
        try copy.saveTaken(keptRow("hub-1", "ok", state: .owed))
        let next = try relaunched(copy, text: "look it over")
        var echo = applied(1, .tuneTurn, ["owner_message_id": .integer(4)])
        echo = ActionRequestPayload(id: "q1", kind: echo.kind, entityID: nil, createdAt: echo.createdAt)
        echo.status = .applied
        echo.result = ["owner_message_id": .integer(4)]
        next.receiveApplied(echo)
        next.apply(ChatsSnapshot())
        XCTAssertEqual(next.drafts.draft(Self.chat).text, "ok")
    }

    /// The owner cut one returned text out and sent the rest: neither comes back, whatever words the message has.
    func testASendUsesEveryReturnTheFieldHeld() async throws {
        let (center, made) = try await openedKeeping([
            keptRow("hub-1", "ok", state: .owed), keptRow("hub-2", "push it", state: .owed, after: 60)
        ], busy([]))
        XCTAssertEqual(made.composer.draft, "ok\n\npush it")
        apply(center, try await send(made, "push it now"))
        try await pollBounded({ !made.composer.isSending }, "applied")
        made.setVisible(false)
        let next = nextRun(center.copy)
        publish(next, busy([entry("hub-1", "ok", error: "couldn't start"), entry("hub-2", "push it", error: "couldn't start")]))
        XCTAssertEqual(next.drafts.draft(Self.chat).text, "")
    }

    // MARK: Files of a taken message

    private static let startFailed = "Watchman couldn't start this message."

    /// A message this phone kept in a run before, as the copy holds it.
    private func keptRow(
        _ turnID: String, _ text: String = later, files: Bool = false, state: ChatTakenRow.State = .waiting, after: TimeInterval = 0
    ) -> ChatTakenRow {
        ChatTakenRow(turnID: turnID, conversationID: Self.chat, text: text, hadFiles: files,
                     at: ChatFixture.now.addingTimeInterval(after), state: state, listed: true)
    }

    private func openedKeeping(_ rows: [ChatTakenRow], _ record: TuneFeed) async throws -> (ChatsCenter, InboxTuneSession) {
        let copy = ChatOfflineCopy.inMemory()
        for row in rows { try copy.saveTaken(row) }
        let center = nextRun(copy)
        return (center, try await openedWatchman(center, record))
    }

    func testLateFailureWithFilesSaysAttachAgain() async throws {
        for text in [Self.later, ""] {
            recorder = RecordingChatSender()
            let (center, made) = try await openedKeeping([keptRow("hub-1", text, files: true)], busy([entry("hub-1", text)]))
            XCTAssertEqual(waiting(made).map(\.text), [text.isEmpty ? WatchmanPhoneText.filesOnly : text])
            publish(center, busy([entry("hub-1", text, error: "couldn't start")]))
            XCTAssertEqual(made.composer.draft, text)
            XCTAssertEqual(made.notice, Self.startFailed + " " + WatchmanPhoneText.attachAgain)
            XCTAssertTrue(waiting(made).isEmpty)
            try await cancelSent(1)
        }
    }

    /// The files of a message taken back do not come with it: the line says so, and the session's screen stays quiet,
    /// since the owner asked for the return.
    func testTakeBackOfAMessageWithFilesSaysAttachAgain() async throws {
        for text in [Self.later, ""] {
            for leaves in [false, true] {
                recorder = RecordingChatSender()
                let (center, made) = try await openedKeeping([keptRow("hub-1", text, files: true)], busy([entry("hub-1", text)]))
                try takeBack(made)
                try await cancelSent(1)
                if leaves { made.setVisible(false) }
                try answerCancel(center, already: false)
                let draft = { center.drafts.draft(Self.chat) }
                try await pollBounded({ draft().notice != nil }, "a line about the files")
                XCTAssertEqual(draft().notice, WatchmanPhoneText.attachAgain)
                XCTAssertEqual(draft().text, text)
                XCTAssertTrue(center.taken.waiting(Self.chat).isEmpty)
                XCTAssertNil(center.taken.returnedLine(session: 412), "the owner asked for it")
            }
        }
    }

    /// Files alone that could not start while the chat was closed: the session's screen says so until the owner knows.
    func testAFilesOnlyFailureStaysOwedUntilTheOwnerKnows() async throws {
        let (center, made) = try await openedKeeping([keptRow("hub-1", "", files: true)], busy([entry("hub-1", "")]))
        made.setVisible(false)
        let failed = busy([entry("hub-1", "", error: "couldn't start")])
        publish(center, failed)
        XCTAssertEqual(center.taken.returnedLine(session: 412), WatchmanPhoneText.messageReturnedFiles, "there is no text to keep")
        try await cancelSent(1)

        let next = nextRun(center.copy)
        publish(next, failed)
        XCTAssertEqual(next.taken.returnedLine(session: 412), WatchmanPhoneText.messageReturnedFiles, "a relaunch keeps it")
        let second = try await reopened(next)
        XCTAssertEqual(second.notice, Self.startFailed + " " + WatchmanPhoneText.attachAgain)
        XCTAssertNil(next.taken.returnedLine(session: 412), "the chat says it")
        second.setVisible(false)
        let last = nextRun(center.copy)
        publish(last, failed)
        XCTAssertNil(last.taken.returnedLine(session: 412))
        XCTAssertNil(last.drafts.draft(Self.chat).notice, "told once")
    }

    // MARK: The phone asks by itself

    /// The message left the Mac's list and no row shows it: the phone asks, and a return nobody asked for has a reason.
    func testAMessageThatVanishedIsAskedAbout() async throws {
        for leaves in [false, true] {
            recorder = RecordingChatSender()
            let (center, made) = try await opened(busy([]))
            let id = try await sendTaken(center, made)
            publish(center, busy([entry(id)]))
            if leaves { made.setVisible(false) }
            publish(center, busy([]))
            try await cancelSent(1)
            XCTAssertEqual(try cancels.map(\.waiting), [true])
            XCTAssertEqual(center.drafts.draft(Self.chat).text, "", "nothing before the answer")
            try answerCancel(center, already: false)
            try await pollBounded({ center.drafts.draft(Self.chat).text == Self.later }, "back")
            XCTAssertEqual(center.drafts.draft(Self.chat).notice, Self.startFailed)
            XCTAssertEqual(center.taken.returnedLine(session: 412), leaves ? WatchmanPhoneText.messageReturned : nil)
            publish(center, Self.record(taken: []))
            XCTAssertEqual(center.drafts.draft(Self.chat).text, Self.later, "once")
            XCTAssertEqual(try cancels.count, 1)
        }
    }

    func testAVanishedMessageThatIsInTheChatReturnsNothing() async throws {
        let (center, made) = try await opened(busy([]))
        let id = try await sendTaken(center, made)
        publish(center, busy([entry(id)]))
        publish(center, busy([]))
        try await cancelSent(1)
        XCTAssertEqual(try center.copy.takenRows().map(\.turnID), [id], "kept until the answer")
        try answerCancel(center, already: true)
        try await pollBounded({ (try? center.copy.takenRows().isEmpty) == true }, "forgotten")
        XCTAssertEqual(made.composer.draft, "")
        XCTAssertNil(made.notice)
    }

    // MARK: A Take back that is not done

    func testARefusedTakeBackLeavesTheMessageWaiting() async throws {
        let (center, made) = try await opened(busy([]))
        let id = try await sendTaken(center, made)
        publish(center, busy([entry(id)]))
        try takeBack(made)
        try await cancelSent(1)
        refuse(center, try sentIndex(.tuneCancel), .writeFailed, "Couldn't save that. Try again.")
        try await pollBounded({ self.waiting(made).first?.action != nil }, "Take back shows again")
        XCTAssertEqual(made.notice, "Couldn't save that. Try again.")
        XCTAssertEqual(made.composer.draft, "")
        publish(center, busy([entry(id)], messages: Self.messages(replyStatus: "partial")))
        center.apply(center.snapshot)
        XCTAssertEqual(try cancels.count, 1, "not asked again by itself")
        XCTAssertEqual(try center.copy.takenRows().map(\.askedByOwner), [false], "a later return is not one the owner asked for")
    }

    // MARK: Stop

    /// The `tune_cancel` of `count` (from 1), for an answer to one that is not the newest.
    private func cancelIndex(_ count: Int) throws -> Int {
        let indices = recorder.sent.indices.filter { recorder.sent[$0].kind == .tuneCancel }
        return try XCTUnwrap(indices.dropFirst(count - 1).first) + 1
    }

    private func patienceSleeps() -> Int { sleeper.requested.filter { $0 == ChatSendCoordinator.echoPatience }.count }

    private struct PressedStop {
        let center: ChatsCenter
        let made: InboxTuneSession
        let id: String
        let stopping: Task<ChatEcho?, Never>
        /// The echo waits asked for before it.
        let sleeps: Int
    }

    /// Takes a message, shows it as the one whose reply is prepared, and presses Stop.
    private func stopPressed() async throws -> PressedStop {
        let (center, made) = try await opened(busy([]))
        let id = try await sendTaken(center, made)
        publish(center, preparing(id))
        let sleeps = patienceSleeps()
        return PressedStop(center: center, made: made, id: id, stopping: stop(made, id), sleeps: sleeps)
    }

    private func stop(_ session: InboxTuneSession, _ id: String) -> Task<ChatEcho?, Never> {
        Task { try? await session.client.send(.cancel(conversationID: Self.chat, turnID: id)) }
    }

    private var couldNotStop: ChatEcho { .refused(code: "unreachable", message: ChatSendCoordinator.couldNotSend) }

    func testStopWhileATakeBackIsOutStopsTheReply() async throws {
        let (center, made) = try await opened(busy([]))
        let id = try await sendTaken(center, made)
        publish(center, preparing(id))
        try takeBack(made)
        try await cancelSent(1)
        let stopping = stop(made, id)
        try await cancelSent(2)
        XCTAssertEqual(try cancels.map(\.waiting), [true, nil], "a plain cancel goes beside the Take back")
        try answerCancel(center, already: false)
        let echo = try await finished(stopping)
        XCTAssertEqual(echo, .applied(.none))
        XCTAssertEqual(made.composer.draft, "", "the plain cancel's answer gives no text back")
        center.receiveApplied(applied(try cancelIndex(1), .tuneCancel, ["already": .bool(false)]))
        try await pollBounded({ made.composer.draft == Self.later }, "back")
        publish(center, busy([]))
        XCTAssertEqual(made.composer.draft, Self.later, "once")
        XCTAssertEqual(try cancels.count, 2)
    }

    /// The plain cancel of such a Stop fails: the owner is told, and the Take back goes on.
    func testAStopBesideATakeBackThatIsRefusedIsSaid() async throws {
        let (center, made) = try await opened(busy([]))
        let id = try await sendTaken(center, made)
        publish(center, preparing(id))
        try takeBack(made)
        try await cancelSent(1)
        let stopping = stop(made, id)
        try await cancelSent(2)
        refuse(center, try cancelIndex(2), .writeFailed, "Couldn't save that. Try again.")
        let echo = try await finished(stopping)
        XCTAssertEqual(echo, .refused(code: ActionReason.writeFailed.rawValue, message: "Couldn't save that. Try again."))
        XCTAssertEqual(try center.copy.takenRows().map(\.state), [.takingBack])
    }

    func testAStopWhoseFirstAnswerIsLostIsSaidAndTheTextComesOnce() async throws {
        let pressed = try await stopPressed()
        let (center, made, id, stopping) = (pressed.center, pressed.made, pressed.id, pressed.stopping)
        try await cancelSent(1)
        try await patienceRanOut(pressed.sleeps + 1)
        let echo = try await finished(stopping)
        XCTAssertEqual(echo, couldNotStop)
        XCTAssertEqual(made.composer.draft, "")
        XCTAssertEqual(try center.copy.takenRows().map(\.state), [.takingBack])
        publish(center, busy([entry(id)]))
        try await cancelSent(2)
        XCTAssertEqual(try cancels.last?.waiting, true)
        try answerCancel(center, already: false)
        try await pollBounded({ made.composer.draft == Self.later }, "back")
        publish(center, busy([]))
        XCTAssertEqual(made.composer.draft, Self.later, "once")
        XCTAssertEqual(try cancels.count, 2)
    }

    func testARefusedStopLeavesTheMessageWaiting() async throws {
        let pressed = try await stopPressed()
        let (center, made, id, stopping) = (pressed.center, pressed.made, pressed.id, pressed.stopping)
        try await cancelSent(1)
        refuse(center, try sentIndex(.tuneCancel), .writeFailed, "Couldn't save that. Try again.")
        let echo = try await finished(stopping)
        XCTAssertEqual(echo, .refused(code: ActionReason.writeFailed.rawValue, message: "Couldn't save that. Try again."))
        XCTAssertEqual(try center.copy.takenRows().map(\.state), [.waiting])
        XCTAssertEqual(try center.copy.takenRows().map(\.askedByOwner), [false])
        publish(center, busy([entry(id)]))
        XCTAssertEqual(made.composer.draft, "")
        XCTAssertEqual(try cancels.count, 1, "not asked again by itself")
    }

    /// The reply is stopped or the message deleted; only the second answer says which.
    func testAStopWhoseSecondAnswerIsLostReturnsTheTextOnce() async throws {
        let pressed = try await stopPressed()
        let (center, made, stopping) = (pressed.center, pressed.made, pressed.stopping)
        try await cancelSent(1)
        try answerCancel(center, already: false)
        try await cancelSent(2)
        try await patienceRanOut(pressed.sleeps + 2)
        let echo = try await finished(stopping)
        XCTAssertEqual(echo, couldNotStop)
        XCTAssertEqual(made.composer.draft, "")
        publish(center, busy([]))
        try await cancelSent(3)
        XCTAssertEqual(try cancels.last?.waiting, true)
        try answerCancel(center, already: false)
        try await pollBounded({ made.composer.draft == Self.later }, "back")
        publish(center, busy([]))
        XCTAssertEqual(made.composer.draft, Self.later, "once")
        XCTAssertEqual(try cancels.count, 3)
    }

    /// The app is killed between the two requests: the kept row asks where the message is.
    func testARelaunchBetweenTheTwoRequestsReturnsTheTextOnce() async throws {
        let center = try await stopPressed().center
        try await cancelSent(1)
        try answerCancel(center, already: false)
        try await cancelSent(2)

        let next = nextRun(center.copy)
        publish(next, busy([]))
        try await cancelSent(3)
        XCTAssertEqual(try cancels.last?.waiting, true)
        try answerCancel(next, already: false)
        try await pollBounded({ next.drafts.draft(Self.chat).followUp.text == Self.later }, "back")
        publish(next, busy([]))
        XCTAssertEqual(next.drafts.draft(Self.chat).followUp.text, Self.later, "once")
        XCTAssertEqual(try cancels.count, 3)
    }

    /// Takes a message, presses Take back and then Stop, so both `tune_cancel`s are out.
    private func takeBackThenStop() async throws -> PressedStop {
        let (center, made) = try await opened(busy([]))
        let id = try await sendTaken(center, made)
        publish(center, preparing(id))
        let before = patienceSleeps()
        try takeBack(made)
        try await cancelSent(1)
        // The Take back's echo wait is parked, so the count below is the Stop's own.
        try await pollBounded({ self.patienceSleeps() > before }, "the Take back waits")
        let sleeps = patienceSleeps()
        let stopping = stop(made, id)
        try await cancelSent(2)
        return PressedStop(center: center, made: made, id: id, stopping: stopping, sleeps: sleeps)
    }

    private func answer(_ count: Int, _ center: ChatsCenter, already: Bool = false) throws {
        center.receiveApplied(applied(try cancelIndex(count), .tuneCancel, ["already": .bool(already)]))
    }

    private func refuseTakeBack(_ center: ChatsCenter) throws {
        refuse(center, try cancelIndex(1), .writeFailed, "Couldn't save that. Try again.")
    }

    /// The refused Take back is asked again: the plain cancel deleted the Mac's row.
    private func assertAskedAgainAndReturned(_ pressed: PressedStop) async throws {
        let (center, made) = (pressed.center, pressed.made)
        try await cancelSent(3)
        XCTAssertEqual(try cancels.last?.waiting, true)
        try answer(3, center)
        try await pollBounded({ made.composer.draft == Self.later }, "back")
        publish(center, busy([]))
        XCTAssertEqual(made.composer.draft, Self.later, "once")
        XCTAssertNil(waiting(made).first)
        XCTAssertEqual(try center.copy.takenRows().map(\.askedByOwner), [true], "the owner asked for it")
        XCTAssertEqual(try cancels.count, 3)
    }

    func testAStopAnsweredBeforeTheTakeBacksRefusalStillReturnsTheText() async throws {
        let pressed = try await takeBackThenStop()
        try answer(2, pressed.center)
        let echo = try await finished(pressed.stopping)
        XCTAssertEqual(echo, .applied(.none))
        try refuseTakeBack(pressed.center)
        try await assertAskedAgainAndReturned(pressed)
    }

    func testAStopAnsweredAfterTheTakeBacksRefusalStillReturnsTheText() async throws {
        let pressed = try await takeBackThenStop()
        try refuseTakeBack(pressed.center)
        try await pollBounded({ self.waiting(pressed.made).first?.action != nil }, "refused")
        try answer(2, pressed.center)
        let echo = try await finished(pressed.stopping)
        XCTAssertEqual(echo, .applied(.none))
        XCTAssertNil(pressed.made.notice, "the refusal's line is gone")
        try await assertAskedAgainAndReturned(pressed)
    }

    /// Another message's line took the refusal's place while the Stop was out: it is not the Stop's to clear.
    func testALateStopLeavesAnotherLineAlone() async throws {
        let pressed = try await takeBackThenStop()
        try refuseTakeBack(pressed.center)
        try await pollBounded({ self.waiting(pressed.made).first?.action != nil }, "refused")
        pressed.center.drafts.setNotice(busyLine, conversation: Self.chat)
        try answer(2, pressed.center)
        _ = try await finished(pressed.stopping)
        XCTAssertEqual(pressed.made.notice, busyLine)
        try await assertAskedAgainAndReturned(pressed)
    }

    /// Killed between the refusal and the Stop's answer: the kept row waits, is gone from the Mac's list, and is asked.
    func testARelaunchBetweenARefusedTakeBackAndTheStopsAnswerReturnsTheText() async throws {
        let pressed = try await takeBackThenStop()
        try refuseTakeBack(pressed.center)
        try await pollBounded({ self.waiting(pressed.made).first?.action != nil }, "refused")

        let next = nextRun(pressed.center.copy)
        publish(next, busy([]))
        try await cancelSent(3)
        try answer(3, next)
        try await pollBounded({ next.drafts.draft(Self.chat).followUp.text == Self.later }, "back")
    }

    func testAStopAnsweredAfterTheTakeBackGivesNothingTwice() async throws {
        let pressed = try await takeBackThenStop()
        let (center, made) = (pressed.center, pressed.made)
        try answer(1, center)
        try await pollBounded({ made.composer.draft == Self.later }, "back")
        try answer(2, center)
        let echo = try await finished(pressed.stopping)
        XCTAssertEqual(echo, .applied(.none))
        publish(center, busy([]))
        XCTAssertEqual(made.composer.draft, Self.later, "once")
        XCTAssertEqual(try cancels.count, 2)
    }

    /// The host closed before either answer: the Stop says so and the Take back is asked again.
    func testALostStopBesideATakeBackIsSaid() async throws {
        let (center, made) = try await opened(busy([]))
        let id = try await sendTaken(center, made)
        publish(center, preparing(id))
        let before = patienceSleeps()
        // Called here, not pressed, so its end can be waited for: it is asked again only once it is over.
        let taking = Task { await center.taken.takeBack(id, conversation: Self.chat, stops: false) }
        try await cancelSent(1)
        try await pollBounded({ self.patienceSleeps() > before }, "the Take back waits")
        let sleeps = patienceSleeps()
        let stopping = stop(made, id)
        try await cancelSent(2)
        try await patienceRanOut(sleeps + 1)
        let echo = try await finished(stopping)
        XCTAssertEqual(echo, couldNotStop)
        let end = try await finished(taking)
        XCTAssertEqual(end, .unanswered)
        XCTAssertEqual(made.composer.draft, "")
        XCTAssertEqual(try center.copy.takenRows().map(\.state), [.takingBack])
        publish(center, busy([]))
        try await cancelSent(3)
        XCTAssertEqual(try cancels.last?.waiting, true)
        try answer(3, center)
        try await pollBounded({ made.composer.draft == Self.later }, "back")
        publish(center, busy([]))
        XCTAssertEqual(made.composer.draft, Self.later, "once")
    }

    func testATakeBackTheMacDoesNotFindReturnsTheText() async throws {
        let (center, made) = try await opened(busy([]))
        let id = try await sendTaken(center, made)
        publish(center, busy([entry(id)]))
        try takeBack(made)
        try await cancelSent(1)
        refuse(center, try sentIndex(.tuneCancel), .notFound, "Not found.")
        try await pollBounded({ made.composer.draft == Self.later }, "back")
        XCTAssertNil(made.notice)
        XCTAssertEqual(try cancels.count, 1)
    }

    private func assertNotAsked(_ center: ChatsCenter, _ made: InboxTuneSession, _ id: String) async throws {
        try takeBack(made)
        try await pollBounded({ made.notice == ChatSendCoordinator.couldNotSend }, "the line says it was not done")
        XCTAssertTrue(try cancels.isEmpty, "the Mac's row is the only lasting copy")
        XCTAssertEqual(waiting(made).map(\.id), [id])
        XCTAssertNotNil(waiting(made).first?.action, "it still waits")
        XCTAssertEqual(made.composer.draft, "")
    }

    func testATakeBackThatCannotBeKeptAsksNothing() async throws {
        let path = NSTemporaryDirectory() + "chat-copy-\(UUID().uuidString).sqlite"
        addTeardownBlock { try? FileManager.default.removeItem(atPath: path) }
        let center = nextRun(try ChatOfflineCopy(path: path))
        let made = try await openedWatchman(center, busy([]))
        let id = try await sendTaken(center, made)
        publish(center, busy([entry(id)]))
        let raw = try DatabaseQueue(path: path)
        try await raw.write { try $0.execute(sql: "ALTER TABLE chat_taken RENAME TO chat_taken_away") }
        try await assertNotAsked(center, made, id)
    }

    /// The copy did not open and the phone keeps nothing past this run: the Mac keeps the message.
    func testATakeBackWithNoLastingCopyAsksNothing() async throws {
        let sleeper: TickSleeper = sleeper
        let center = ChatsCenter(
            sender: recorder.sender, copyUnavailable: true, now: { ChatFixture.now }, sleep: { try await sleeper.sleep($0) }
        )
        center.taken.deviceID = Self.phone
        let made = try await openedWatchman(center, busy([]))
        let id = try await sendTaken(center, made)
        publish(center, busy([entry(id)]))
        try await assertNotAsked(center, made, id)
    }

    // MARK: Stop on a message whose reply is prepared

    /// The Mac's record while the reply of its taken message `id` is prepared: the turn is this phone's to stop.
    private func preparing(_ id: String) -> TuneFeed {
        TuneFeed(
            feed: ChatFeed(conversation: .init(id: Self.chat, title: "Goal"), messages: Self.messages()), running: true, stoppable: true,
            turnID: id, startedBy: Self.phone, proposals: [], notice: nil, more: false, branches: true, runningMessageID: nil,
            notes: [], taken: [entry(id)], checking: false
        )
    }

    func testStopWhilePreparingReturnsTheTextOnce() async throws {
        let (center, made) = try await opened(busy([]))
        let id = try await sendTaken(center, made)
        publish(center, preparing(id))
        let stop = Task { try? await made.client.send(.cancel(conversationID: Self.chat, turnID: id)) }
        try await cancelSent(1)
        XCTAssertNil(try cancels.first?.waiting, "a plain Stop: the Mac ends the child too")
        try answerCancel(center, already: false)
        // The Mac says the same of a reply it stopped: it is asked where the message is.
        try await cancelSent(2)
        XCTAssertEqual(try cancels.last?.waiting, true)
        XCTAssertEqual(made.composer.draft, "", "nothing before that answer")
        try answerCancel(center, already: false)
        let echo = try await finished(stop)
        XCTAssertEqual(echo, .applied(.none))
        XCTAssertEqual(made.composer.draft, Self.later)
        XCTAssertNil(made.notice, "the owner asked for it")
        publish(center, busy([]))
        XCTAssertEqual(made.composer.draft, Self.later, "once")
        XCTAssertEqual(try cancels.count, 2)
    }

    /// The owner's row was written before the Stop came: the reply ends and the message stays in the chat.
    func testStopAfterTheStartReturnsNothing() async throws {
        let (center, made) = try await opened(busy([]))
        let id = try await sendTaken(center, made)
        publish(center, preparing(id))
        let stop = Task { try? await made.client.send(.cancel(conversationID: Self.chat, turnID: id)) }
        try await cancelSent(1)
        XCTAssertNil(try cancels.first?.waiting)
        try answerCancel(center, already: false)
        try await cancelSent(2)
        publish(center, Self.record(messages: Self.messages() + [ChatFixture.message(4, "user", Self.later)], taken: []))
        try answerCancel(center, already: true)
        let echo = try await finished(stop)
        XCTAssertEqual(echo, .applied(.none))
        XCTAssertEqual(made.composer.draft, "")
        XCTAssertEqual(try center.copy.takenRows().map(\.turnID), [])
        XCTAssertEqual(try cancels.count, 2)
    }

    /// The Mac took it, its answer never came, and the phone gave the text back under its key: the failure adds no copy,
    /// and the text is a new message from then on.
    func testLateFailureOfAnUnansweredSendAddsNoCopy() async throws {
        let (center, made) = try await opened(busy([]))
        let turn = try await send(made, Self.later)
        let id = "hub-" + (try key(turn))
        made.setVisible(false)
        made.follow(Self.inputs(mac: .offline))
        try await patienceRanOut(2)
        try await pollBounded({ !made.composer.isSending && center.sending.pending[Self.chat] == nil }, "gave up")
        try await pollBounded({ center.drafts.draft(Self.chat).followUp.held?.key == (try? self.key(turn)) }, "kept under its key")
        publish(center, busy([entry(id, error: "couldn't start")]))
        XCTAssertEqual(center.drafts.draft(Self.chat).text, Self.later, "once")
        XCTAssertEqual(center.drafts.draft(Self.chat).notice, WatchmanPhoneText.couldNotStart("couldn't start", hadFiles: false))
        XCTAssertNil(center.drafts.draft(Self.chat).followUp.held, "the Mac has no message under that key any more")
    }

    // MARK: Take back

    func testTakeBackReturnsTheTextOnce() async throws {
        let (center, made) = try await opened(busy([]))
        let id = try await sendTaken(center, made)
        publish(center, busy([entry(id)]))
        type(made, "typed since")
        try takeBack(made)
        try await cancelSent(1)
        XCTAssertEqual(try cancels.first?.turnID, id)
        XCTAssertEqual(try cancels.first?.waiting, true)
        XCTAssertEqual(made.composer.draft, "typed since", "nothing returns before the Mac's answer")
        XCTAssertNil(waiting(made).first?.action, "asked once")
        XCTAssertEqual(drawn(Self.later, made), 1)
        try answerCancel(center, already: false)
        try await pollBounded({ made.composer.draft == Self.later + "\n\ntyped since" }, "the text is back")
        XCTAssertNil(made.notice, "the owner asked for it: no line")
        XCTAssertTrue(waiting(made).isEmpty, "the record still names it")
        publish(center, busy([]))
        XCTAssertTrue(waiting(made).isEmpty)
        XCTAssertEqual(made.composer.draft, Self.later + "\n\ntyped since")
        XCTAssertEqual(try cancels.count, 1)
    }

    func testTakeBackAfterTheStartLeavesTheMessage() async throws {
        let (center, made) = try await opened(busy([]))
        let id = try await sendTaken(center, made)
        publish(center, busy([entry(id)]))
        try takeBack(made)
        try await cancelSent(1)
        publish(center, busy([], messages: Self.messages() + [ChatFixture.message(4, "user", Self.later)]))
        try answerCancel(center, already: true)
        let isForgotten = { (try? center.copy.takenRows().isEmpty) == true }
        try await pollBounded({ made.conversation.messages.count == 3 && isForgotten() }, "the row shows")
        XCTAssertEqual(made.composer.draft, "", "the message is in the chat")
        XCTAssertEqual(drawn(Self.later, made), 1)
        publish(nextRun(center.copy), busy([], messages: Self.messages()))
        XCTAssertEqual(try cancels.count, 1, "nothing is asked again")
    }

    func testTakeBackSettlesAfterARelaunch() async throws {
        let (center, made) = try await opened(busy([]))
        let id = try await sendTaken(center, made)
        publish(center, busy([entry(id)]))
        try takeBack(made)
        try await cancelSent(1)
        made.setVisible(false)
        // Killed before the answer: the next run asks again, and the field stays empty until it is told.
        let next = nextRun(center.copy)
        publish(next, busy([entry(id)]))
        try await cancelSent(2)
        XCTAssertEqual(try cancels.last?.waiting, true)
        XCTAssertEqual(next.drafts.draft(Self.chat).text, "")
        try answerCancel(next, already: false)
        try await pollBounded({ next.drafts.draft(Self.chat).text == Self.later }, "back, once")
        publish(next, busy([]))
        XCTAssertEqual(next.drafts.draft(Self.chat).text, Self.later)
    }

    func testTakeBackWhileTheMacIsAwayChangesNothing() async throws {
        let (center, made) = try await opened(busy([]))
        let id = try await sendTaken(center, made)
        publish(center, busy([entry(id)]))
        made.follow(Self.inputs(mac: .offline))
        try takeBack(made)
        try await pollBounded({ made.notice == ChatText.waitingForHub(.mac) }, "the line says why")
        XCTAssertTrue(try cancels.isEmpty)
        XCTAssertEqual(waiting(made).map(\.id), [id])
        XCTAssertEqual(made.composer.draft, "")
    }

    func testLateFailureAfterTakeBackIsKeptInTheDraft() async throws {
        let (center, made) = try await opened(busy([]))
        let id = try await sendTaken(center, made)
        publish(center, busy([entry(id)]))
        try takeBack(made)
        try await cancelSent(1)
        // The turn failed to start before the Mac heard the Take back.
        publish(center, busy([entry(id, error: "couldn't start")]))
        XCTAssertEqual(made.composer.draft, Self.later)
        try answerCancel(center, already: false)
        publish(center, busy([]))
        publish(center, Self.record(taken: []))
        XCTAssertEqual(made.composer.draft, Self.later, "one copy, whichever came first")
        XCTAssertEqual(center.drafts.draft(Self.chat).text, Self.later)
    }

    /// The session was taken back (or its goal met) while the message waited.
    func testSessionTakeBackReturnsTheTextOnce() async throws {
        for reason in ["taken back", "goal reached"] {
            recorder = RecordingChatSender()
            let (center, made) = try await opened(busy([]))
            let id = try await sendTaken(center, made)
            made.setVisible(false)
            publish(center, Self.record(taken: [entry(id, error: reason)]))
            publish(center, Self.record(messages: Self.messages(replyStatus: "partial"), taken: [entry(id, error: reason)]))
            XCTAssertEqual(center.drafts.draft(Self.chat).text, Self.later, reason)
            XCTAssertEqual(center.drafts.draft(Self.chat).notice, "Watchman couldn't start this message: \(reason).")
            try await cancelSent(1)
        }
    }

    func testReturnedMessageLineOnTheSessionScreen() async throws {
        let (center, made) = try await opened(busy([]))
        let id = try await sendTaken(center, made)
        made.setVisible(false)
        XCTAssertNil(center.taken.returnedLine(session: 412))
        publish(center, busy([entry(id, error: "taken back")]))
        XCTAssertEqual(center.taken.returnedLine(session: 412), WatchmanPhoneText.messageReturned)
        XCTAssertNil(center.taken.returnedLine(session: 413), "another session's")
        let next = nextRun(center.copy)
        next.apply(ChatsSnapshot())
        XCTAssertEqual(next.taken.returnedLine(session: 412), WatchmanPhoneText.messageReturned, "a relaunch keeps it")
        next.taken.dismissReturnedLine(session: 412)
        XCTAssertNil(next.taken.returnedLine(session: 412), "once")
        XCTAssertNil(nextRun(center.copy).taken.returnedLine(session: 412))
        _ = try await reopened(center)
        XCTAssertNil(center.taken.returnedLine(session: 412), "the open chat shows it itself")
    }

    /// The session's screen asks for the record of the chat it knows, and never starts one.
    func testTheSessionScreenAsksForTheRecordOfAKnownChat() async throws {
        let (center, made) = try await opened(busy([]))
        made.setVisible(false)
        let next = nextRun(center.copy)
        let before = try recorder.params(TuneFeedRequestParams.self).count
        next.taken.requestRecord(session: 999)
        next.taken.requestRecord(session: 412)
        try await pollBounded({ ((try? self.recorder.params(TuneFeedRequestParams.self).count) ?? 0) == before + 1 }, "asked once")
        XCTAssertEqual(try recorder.params(TuneFeedRequestParams.self).last?.conversationID, Self.chat)
        XCTAssertEqual(recorder.sent.filter { $0.kind == .watchmanChatStart }.count, 1, "the chat's own start only")
    }

    // MARK: Lines, Stop, the older Mac

    func testWithoutTakenThePhoneQueues() async throws {
        let (center, made) = try await opened(Self.record(running: true))
        type(made, Self.later)
        made.send()
        try await pollBounded({ !made.composer.queued.isEmpty }, "queued behind the running turn, as an older Mac needs")
        XCTAssertEqual(turns, 0)
        let ended = Self.messages() + [ChatFixture.message(5, "assistant", "Checked", status: "complete")]
        publish(center, Self.record(messages: ended))
        try await pollBounded({ self.turns == 1 }, "it goes when the turn ends")
    }

    func testCheckLineOnlyWithAWaitingMessage() async throws {
        let (center, made) = try await opened(busy([], checking: true))
        XCTAssertTrue(waiting(made).isEmpty, "a check alone says nothing")
        let first = entry("hub-1", "One")
        let second = entry("hub-2", "Two")
        publish(center, busy([first, second], checking: true))
        XCTAssertEqual(waiting(made).map(\.line), ["Watchman is finishing a check. It answers you next.", nil], "under the oldest")
        publish(center, busy([first, second]))
        XCTAssertEqual(waiting(made).map(\.line), [nil, nil], "an ordinary turn runs")
    }

    func testNoStopDuringACheck() async throws {
        let (center, made) = try await opened(busy([], checking: true))
        try await pollBounded({ made.conversation.isTurnRunning }, "the check runs")
        XCTAssertFalse(made.conversation.canStop)
        type(made, Self.later)
        XCTAssertTrue(made.composer.canSend, "Send, no Stop")
        _ = try await sendTaken(center, made)
        XCTAssertFalse(made.conversation.canStop, "the message waits: only Take back")
    }

    func testSixthMessageComesBackWithItsLine() async throws {
        let line = "Five messages wait for Watchman already. Send this one later."
        let (center, made) = try await opened(busy((1...5).map { entry("hub-\($0)", "Message \($0)") }))
        let turn = try await send(made, "Message 6")
        refuse(center, turn, .conversationBusy, line)
        try await pollBounded({ !made.composer.isSending }, "refused")
        XCTAssertEqual(made.composer.typedDraft, "Message 6")
        XCTAssertEqual(made.composer.notice, line, "the Mac's own line")
        XCTAssertEqual(waiting(made).count, 5)
        XCTAssertEqual(drawn("Message 6", made), 0)
    }

    private func lateMessage(readOnly: Bool, pickDropped: Bool) -> ChatFeed.Message {
        ChatFeed.Message(
            id: 4, role: "user", text: Self.later, status: "complete", createdAt: ChatFixture.now, steps: [],
            readOnly: readOnly, pickDropped: pickDropped)
    }

    func testReadOnlyLineUnderAnOldMessage() {
        let line = "This message waited too long, so Watchman only read it. Send it again if it still counts."
        XCTAssertEqual(WatchmanPhoneText.notes(under: lateMessage(readOnly: true, pickDropped: false)), [line])
        XCTAssertEqual(WatchmanPhoneText.notes(under: lateMessage(readOnly: false, pickDropped: false)), [])
    }

    func testDroppedPickLineUnderTheMessage() {
        let line = "The model you picked is not available now. Watchman answered with Auto."
        XCTAssertEqual(WatchmanPhoneText.notes(under: lateMessage(readOnly: false, pickDropped: true)), [line])
        XCTAssertEqual(WatchmanPhoneText.notes(under: lateMessage(readOnly: true, pickDropped: true)).count, 2, "both show")
    }
}
