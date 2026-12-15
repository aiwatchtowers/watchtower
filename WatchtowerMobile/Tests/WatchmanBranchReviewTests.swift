import ChatUI
import ChatWire
import WatchtowerKit
@testable import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// The goal chat's row rules after the branch review (#3014): quota stops, notes, clipped text, the edit's set-aside
/// text and Cancel Edit, a blank edit with files, a recovered edit, a branch select by the sheet's chat, and the
/// outbox's regenerate.
@MainActor
final class WatchmanBranchReviewTests: WatchmanBranchHarness {
    // MARK: - Quota

    /// A reply stopped at the provider's quota offers neither Regenerate nor Retry (provider-fallback.md), error or
    /// partial; its switcher stays. Asked anyway, the client refuses without sending.
    func testQuotaStoppedReplyOffersNeitherRegenerateNorRetry() async throws {
        for status in ["error", "partial"] {
            let recorder = RecordingChatSender()
            self.recorder = recorder
            let center = ChatFixture.center(recorder, sleeper: sleeper)
            let made = try await openedWatchman(
                center, Self.record(messages: Self.messages(replyStatus: status, errorCode: "quota_exhausted"))
            )
            let context = made.feedContext(openURL: { _ in }, copy: { _ in })
            let reply = try XCTUnwrap(made.conversation.messages.first { $0.id == 2 })
            XCTAssertFalse(context.rowActions.canRegenerate?(reply) ?? true, "\(status): no Regenerate")
            XCTAssertFalse(context.partActions.canRetry?(2) ?? true, "\(status): no Retry")
            XCTAssertEqual(reply.siblings.count, 2, "\(status): the switcher stays")
            let echo = try await made.client.send(.turn(ChatTurnRequest(conversationID: Self.chat, mode: .regenerate,
                                                                        messageID: 2, text: "", clientKey: "q-\(status)")))
            guard case let .refused(_, message) = echo else { return XCTFail("\(status): refused expected") }
            XCTAssertEqual(message, TuneChatClient.quotaStoppedLine)
            XCTAssertFalse(recorder.sent.contains { $0.kind == .tuneTurn }, "\(status): nothing sent")
        }
    }

    // MARK: - Notes and goal reports

    /// Watchman's note is no reply: no Regenerate, no Retry, and a trailing note leaves Retry on the failed reply.
    func testTrailingNoteNeitherGetsActionsNorHidesRetry() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let messages = Self.messages(replyStatus: "error", errorCode: "internal")
            + [ChatFixture.message(4, "assistant", "Goal reached")]
        let made = try await openedWatchman(center, Self.record(messages: messages, notes: [4]))
        let context = made.feedContext(openURL: { _ in }, copy: { _ in })
        let note = try XCTUnwrap(made.conversation.messages.last)
        XCTAssertEqual(note.id, 4)
        XCTAssertFalse(context.rowActions.canRegenerate?(note) ?? true, "a note is not regenerated")
        XCTAssertFalse(context.partActions.canRetry?(4) ?? true, "nor retried")
        XCTAssertTrue(context.partActions.canRetry?(2) ?? false, "the failed reply under the note keeps Retry")
        let reply = try XCTUnwrap(made.conversation.messages.first { $0.id == 2 })
        XCTAssertTrue(context.rowActions.canRegenerate?(reply) ?? false, "a real reply regenerates")
    }

    /// A reply cut part-way (`partial`) with a code a retry helps gets Retry, as on the Mac; a plain stop does not.
    func testPartialReplyWithARetryableCodeGetsRetry() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let made = try await openedWatchman(center, Self.record(messages: Self.messages(replyStatus: "partial", errorCode: "internal")))
        var context = made.feedContext(openURL: { _ in }, copy: { _ in })
        XCTAssertTrue(context.partActions.canRetry?(2) ?? false)
        publish(center, Self.record(messages: Self.messages(replyStatus: "partial")))
        try await pollBounded({ made.conversation.messages.last?.errorCode == nil }, "a plain stop")
        context = made.feedContext(openURL: { _ in }, copy: { _ in })
        XCTAssertFalse(context.partActions.canRetry?(2) ?? true)
    }

    // MARK: - Edit

    /// A clipped message (`text_cut`) has no Edit: the edit would drop its hidden tail.
    func testClippedMessageHasNoEdit() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let clipped = ChatFeed.Message(id: 1, role: "user", text: "How far", textCut: true, createdAt: ChatFixture.now)
        let made = try await openedWatchman(center, Self.record(messages: [clipped] + Self.messages().dropFirst()))
        let context = made.feedContext(openURL: { _ in }, copy: { _ in })
        XCTAssertFalse(context.rowActions.canEdit?(try XCTUnwrap(made.conversation.messages.first)) ?? true)
        let whole = ChatFixture.message(1, "user", "How far?")
        XCTAssertTrue(context.rowActions.canEdit?(whole) ?? false)
    }

    /// Edit over an unsent follow-up (the Mac's `draftBeforeEdit`): the follow-up is set aside, never saved as the
    /// chat's draft while editing, and Cancel Edit puts it back.
    func testEditSetsTheFollowUpAsideAndCancelRestoresIt() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let made = try await openedWatchman(center)
        made.composer.draft = "And the deadline?"
        made.keepDraft()
        made.feedContext(openURL: { _ in }, copy: { _ in }).rowActions.edit(try XCTUnwrap(made.conversation.messages.first))
        XCTAssertEqual(made.composer.editing, 1)
        XCTAssertEqual(made.composer.draft, "How far?")
        made.composer.draft = "How far now?"
        made.keepDraft()
        XCTAssertEqual(center.drafts.draft(Self.chat).text, "And the deadline?", "the edit text is never the chat's draft")
        made.cancelEdit()
        XCTAssertNil(made.composer.editing)
        XCTAssertEqual(made.composer.draft, "And the deadline?")
        XCTAssertEqual(center.drafts.draft(Self.chat).text, "And the deadline?")
        XCTAssertNil(center.drafts.draft(Self.chat).editing)
    }

    /// The edit went: the set-aside follow-up comes back in the field (as the Mac's `endEdit`).
    func testAppliedEditBringsTheFollowUpBack() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let made = try await openedWatchman(center)
        made.composer.draft = "And the deadline?"
        made.beginEdit(try XCTUnwrap(made.conversation.messages.first))
        made.composer.draft = "How far now?"
        made.send()
        try await pollBounded({ self.recorder.sent.contains { $0.kind == .tuneTurn } }, "tune_turn sent")
        XCTAssertEqual(try XCTUnwrap(try recorder.params(TuneTurnParams.self).first).turnMode, .edit)
        center.receiveApplied(applied(try sentIndex(.tuneTurn), .tuneTurn, ["owner_message_id": .integer(4)]))
        try await pollBounded({ made.composer.editing == nil && made.composer.draft == "And the deadline?" }, "the follow-up is back")
        XCTAssertEqual(center.drafts.draft(Self.chat).text, "And the deadline?")
    }

    /// A blank edit of a message with files is a message (the Mac's `editKeepsFiles`); without files it is not.
    func testBlankEditOfAMessageWithFilesCanSend() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let withFiles = ChatFeed.Message(id: 1, role: "user", text: "See the plan", createdAt: ChatFixture.now,
                                         attachments: [.init(id: 30, name: "plan.md", mime: "text/markdown", size: 12)])
        let made = try await openedWatchman(center, Self.record(messages: [withFiles] + Self.messages().dropFirst()))
        made.beginEdit(try XCTUnwrap(made.conversation.messages.first))
        made.composer.draft = ""
        XCTAssertTrue(made.composer.canSend, "the files stay with the edit")
        made.cancelEdit()
        made.beginEdit(ChatFixture.message(1, "user", "How far?"))
        made.composer.draft = ""
        XCTAssertFalse(made.composer.canSend, "no text, no files: nothing to send")
    }

    /// Restart: an edit the tower refused after a relaunch comes back as an edit of the same message, so the next Send
    /// is an edit, not a new message.
    func testRecoveredEditRefusedAfterRelaunchStaysAnEdit() async throws {
        let copy = try ChatOfflineCopy(path: nil)
        let sleeper: TickSleeper = sleeper
        let first = ChatsCenter(sender: recorder.sender, copy: copy, now: { ChatFixture.now }, sleep: { try await sleeper.sleep($0) })
        let made = try await openedWatchman(first)
        made.beginEdit(try XCTUnwrap(made.conversation.messages.first))
        made.composer.draft = "How far now?"
        made.send()
        try await pollBounded({ (try? copy.outgoing().sends.first?.turnActionID) != nil }, "kept")
        let turn = try XCTUnwrap(try copy.outgoing().sends.first?.turnActionID)
        made.setVisible(false)

        // Killed. The hub refused the edit meanwhile.
        let relaunched = RecordingChatSender()
        recorder = relaunched
        let second = ChatsCenter(sender: relaunched.sender, copy: copy, now: { ChatFixture.now }, sleep: { try await sleeper.sleep($0) })
        var refused = ChatsSnapshot()
        refused.failures[turn] = ChatActionFailure(reason: .conflict, message: Self.staleLine)
        second.apply(refused)
        XCTAssertEqual(second.drafts.draft(Self.chat).editing, 1)
        let reopened = try await openedWatchman(second)
        XCTAssertEqual(reopened.composer.editing, 1, "still the edit of message 1")
        XCTAssertEqual(reopened.composer.draft, "How far now?")
        reopened.send()
        try await pollBounded({ relaunched.sent.contains { $0.kind == .tuneTurn } }, "sent again")
        let again = try XCTUnwrap(try relaunched.params(TuneTurnParams.self).first)
        XCTAssertEqual(again.turnMode, .edit)
        XCTAssertEqual(again.messageID, 1)
    }

    /// Restart: an edit still queued at the relaunch and refused while the chat is open comes back as the same edit.
    func testRecoveredEditStillQueuedComesBackAsAnEdit() async throws {
        let copy = try ChatOfflineCopy(path: nil)
        let sleeper: TickSleeper = sleeper
        let first = ChatsCenter(sender: recorder.sender, copy: copy, now: { ChatFixture.now }, sleep: { try await sleeper.sleep($0) })
        let made = try await openedWatchman(first)
        made.beginEdit(try XCTUnwrap(made.conversation.messages.first))
        made.composer.draft = "How far now?"
        made.send()
        try await pollBounded({ (try? copy.outgoing().sends.first?.turnActionID) != nil }, "kept")
        let turn = try XCTUnwrap(try copy.outgoing().sends.first?.turnActionID)
        let params = try XCTUnwrap(recorder.sent.first { $0.kind == .tuneTurn }).params
        made.setVisible(false)

        let relaunched = RecordingChatSender()
        recorder = relaunched
        let second = ChatsCenter(sender: relaunched.sender, copy: copy, now: { ChatFixture.now }, sleep: { try await sleeper.sleep($0) })
        var queued = ChatsSnapshot()
        queued.queued = [turn: QueuedChatAction(kind: .tuneTurn, params: params)]
        second.apply(queued)
        let reopened = try await openedWatchman(second)
        XCTAssertNil(reopened.composer.editing, "nothing came back yet")
        var refused = second.snapshot
        refused.queued = [:]
        refused.failures[turn] = ChatActionFailure(reason: .conflict, message: Self.staleLine)
        second.apply(refused)
        try await pollBounded({ reopened.composer.editing == 1 }, "the edit is back")
        XCTAssertEqual(reopened.composer.draft, "How far now?")
    }

    // MARK: - Branch select

    /// The select goes into the sheet's chat whatever the shown record holds: a message gone from it answers with the
    /// tower's own line, never "only on the Mac".
    func testSelectOfAGoneMessageShowsTheTowerLine() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let made = try await openedWatchman(center)
        let select = Task { await made.conversation.selectBranch(99) }
        try await pollBounded({ self.recorder.sent.contains { $0.kind == .tuneBranchSelect } }, "tune_branch_select sent")
        XCTAssertEqual(try recorder.params(TuneBranchSelectParams.self), [TuneBranchSelectParams(conversationID: Self.chat, messageID: 99)])
        let gone = "This message no longer exists on your Mac"
        refuse(center, try sentIndex(.tuneBranchSelect), .notFound, gone)
        _ = try await finished(select)
        XCTAssertEqual(made.composer.line, gone)
    }

    /// Lost answer: a select is idempotent and kept nowhere. Unanswered it says "could not send", and the next tap
    /// sends the same select again; nothing waits for a relaunch.
    func testLostSelectSaysSoAndATapRepeatsIt() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let made = try await openedWatchman(center)
        // The start's own patience is in the list already: the select's is the next one.
        let patience = { self.sleeper.requested.filter { $0 == ChatSendCoordinator.echoPatience }.count }
        let before = patience()
        let select = Task { await made.conversation.selectBranch(3) }
        try await pollBounded({ patience() > before }, "the select's patience")
        sleeper.tick()
        _ = try await finished(select)
        XCTAssertEqual(made.conversation.notice, ChatSendCoordinator.couldNotSend)
        XCTAssertNil(center.sending.pending[Self.chat], "nothing kept for a relaunch")
        let again = Task { await made.conversation.selectBranch(3) }
        try await pollBounded({ (try? self.recorder.params(TuneBranchSelectParams.self).count) == 2 }, "sent again")
        let both = try recorder.params(TuneBranchSelectParams.self)
        XCTAssertEqual(both[0], both[1], "the same select")
        center.receiveApplied(applied(try sentIndex(.tuneBranchSelect), .tuneBranchSelect))
        _ = try await finished(again)
        XCTAssertNil(made.conversation.notice)
    }

    // MARK: - Outbox

    /// Lost answer and restart for a regenerate: kept with its mode and message, resent with the same key, and a
    /// relaunch waits for it; refused after a relaunch, only the reason shows (a regenerate has no text to give back).
    func testOutboxResendKeepsARegenerate() async throws {
        let copy = try ChatOfflineCopy(path: nil)
        let sleeper: TickSleeper = sleeper
        let first = ChatsCenter(sender: recorder.sender, copy: copy, now: { ChatFixture.now }, sleep: { try await sleeper.sleep($0) })
        let made = try await openedWatchman(first)
        let regenerate = Task { await made.conversation.regenerate(2) }
        try await pollBounded({ (try? copy.outgoing().sends.first?.turnActionID) != nil }, "kept")
        let kept = try XCTUnwrap(try copy.outgoing().sends.first)
        XCTAssertEqual(kept.mode, "regenerate")
        XCTAssertEqual(kept.messageID, 2)
        let sent = try XCTUnwrap(recorder.sent.first { $0.kind == .tuneTurn })
        let wire = try TuneTurnParams(wireParams: sent.params)
        XCTAssertEqual(wire.clientKey, kept.clientKey)
        XCTAssertEqual(wire.turnMode, .regenerate)
        XCTAssertEqual(wire.messageID, 2)
        let turn = try XCTUnwrap(kept.turnActionID)

        // Killed. The next launch finds it still queued: it waits for it by its key.
        let second = ChatsCenter(sender: RecordingChatSender().sender, copy: copy, now: { ChatFixture.now },
                                 sleep: { try await sleeper.sleep($0) })
        var queued = ChatsSnapshot()
        queued.queued = [turn: QueuedChatAction(kind: .tuneTurn, params: sent.params)]
        second.apply(queued)
        let pending = try XCTUnwrap(second.sending.pending[Self.chat])
        XCTAssertEqual(pending.mode, .regenerate)
        XCTAssertEqual(pending.clientKey, kept.clientKey)

        // Then refused: the reason shows, no text comes back into the field.
        var refused = second.snapshot
        refused.queued = [:]
        refused.failures[turn] = ChatActionFailure(reason: .conflict, message: Self.staleLine)
        second.apply(refused)
        try await pollBounded({ second.drafts.draft(Self.chat).notice == Self.staleLine }, "the reason")
        XCTAssertEqual(second.drafts.draft(Self.chat).text, "")
        XCTAssertNil(second.drafts.draft(Self.chat).editing)
        XCTAssertTrue(try copy.outgoing().sends.isEmpty)
        first.receiveApplied(applied(try sentIndex(.tuneTurn), .tuneTurn, ["owner_message_id": .integer(1)]))
        _ = try await finished(regenerate)
    }
}
