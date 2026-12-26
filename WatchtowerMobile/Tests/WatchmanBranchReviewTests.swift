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

    // MARK: - Edit, rereview (#3014 fix round 2)

    /// A recovered edit of a message with files keeps `editKeepsFiles`: blank, it can still be sent, whether it comes
    /// back before the sheet opens or while it is open.
    func testRecoveredEditKeepsItsFiles() async throws {
        let withFiles = ChatFeed.Message(id: 1, role: "user", text: "See the plan", createdAt: ChatFixture.now,
                                         attachments: [.init(id: 30, name: "plan.md", mime: "text/markdown", size: 12)])
        let record = Self.record(messages: [withFiles] + Self.messages().dropFirst())
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        center.drafts.restore(ChatDraft(editing: 1, notice: Self.staleLine), conversation: Self.chat, editApart: true)
        let made = try await openedWatchman(center, record)
        try await pollBounded({ made.composer.editing == 1 && made.composer.editKeepsFiles }, "the edit with its files")
        XCTAssertTrue(made.composer.canSend, "a blank edit keeps the message's files")

        made.cancelEdit()
        XCTAssertFalse(made.composer.editKeepsFiles)
        center.drafts.restore(ChatDraft(editing: 1, notice: Self.staleLine), conversation: Self.chat, editApart: true)
        try await pollBounded({ made.composer.editing == 1 && made.composer.editKeepsFiles }, "back while open")
        XCTAssertTrue(made.composer.canSend)
    }

    /// Host gone mid-send: an edit sent, the sheet closed, then refused. Its words and target are kept as a recovered
    /// edit, apart from the follow-up it set aside; the sheet shown again still edits, and Cancel Edit gives the
    /// follow-up back.
    func testEditRefusedAfterTheSheetClosedIsKeptAsAnEdit() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let made = try await openedWatchman(center)
        made.composer.draft = "And the deadline?"
        made.keepDraft()
        made.beginEdit(try XCTUnwrap(made.conversation.messages.first))
        made.composer.draft = "How far now?"
        made.send()
        try await pollBounded({ self.recorder.sent.contains { $0.kind == .tuneTurn } }, "tune_turn sent")
        made.setVisible(false)
        XCTAssertEqual(center.drafts.draft(Self.chat).text, "And the deadline?", "nothing kept while it is on its way")
        refuse(center, try sentIndex(.tuneTurn), .conflict, Self.staleLine)
        try await pollBounded({ center.drafts.draft(Self.chat).editing == 1 }, "kept as an edit")
        let kept = center.drafts.draft(Self.chat)
        XCTAssertEqual(kept.text, "How far now?")
        XCTAssertEqual(kept.beforeEdit?.text, "And the deadline?")
        XCTAssertNotNil(kept.notice)

        made.setVisible(true)
        XCTAssertEqual(made.composer.editing, 1)
        XCTAssertEqual(made.composer.draft, "How far now?")
        made.cancelEdit()
        XCTAssertEqual(made.composer.draft, "And the deadline?")
        XCTAssertEqual(center.drafts.draft(Self.chat).text, "And the deadline?")
        XCTAssertNil(center.drafts.draft(Self.chat).editing)
        XCTAssertNil(center.drafts.draft(Self.chat).beforeEdit)
    }

    /// An edit closed with the sheet while not on its way is kept as a recovered edit too, never as the plain draft.
    func testEditLeftOpenWhenTheSheetClosesIsKeptAsAnEdit() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let made = try await openedWatchman(center)
        made.composer.draft = "And the deadline?"
        made.keepDraft()
        made.beginEdit(try XCTUnwrap(made.conversation.messages.first))
        made.composer.draft = "How far now?"
        made.setVisible(false)
        let kept = center.drafts.draft(Self.chat)
        XCTAssertEqual(kept.editing, 1)
        XCTAssertEqual(kept.text, "How far now?")
        XCTAssertEqual(kept.beforeEdit?.text, "And the deadline?")
    }

    /// Restart: an edit refused after a relaunch while a follow-up was typed in the open sheet. The two are never
    /// merged: the edit takes the field with its target, the follow-up is set aside, and Cancel Edit brings it back.
    func testRecoveredEditAndAFollowUpTypedMeanwhileStayApart() async throws {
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
        reopened.composer.draft = "Also the budget?"
        reopened.keepDraft()
        var refused = second.snapshot
        refused.queued = [:]
        refused.failures[turn] = ChatActionFailure(reason: .conflict, message: Self.staleLine)
        second.apply(refused)
        try await pollBounded({ reopened.composer.editing == 1 }, "the edit is back")
        XCTAssertEqual(reopened.composer.draft, "How far now?", "the edit alone, not merged")
        XCTAssertEqual(second.drafts.draft(Self.chat).text, "How far now?")
        XCTAssertEqual(second.drafts.draft(Self.chat).beforeEdit?.text, "Also the budget?")
        reopened.cancelEdit()
        XCTAssertNil(reopened.composer.editing)
        XCTAssertEqual(reopened.composer.draft, "Also the budget?")
        XCTAssertEqual(second.drafts.draft(Self.chat).text, "Also the budget?")
    }

    /// Cancel Edit is off while the edit is on its way (its answer settles the field): pressed anyway it does
    /// nothing, and once the edit applied the follow-up and its quote come back whole.
    func testCancelEditIsOffWhileTheEditIsOnItsWay() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let made = try await openedWatchman(center)
        made.composer.draft = "Hello again"
        made.composer.addQuote("Two criteria left")
        made.keepDraft()
        made.beginEdit(try XCTUnwrap(made.conversation.messages.first))
        XCTAssertTrue(made.canCancelEdit)
        made.composer.draft = "How far now?"
        made.send()
        try await pollBounded({ self.recorder.sent.contains { $0.kind == .tuneTurn } }, "tune_turn sent")
        XCTAssertFalse(made.canCancelEdit)
        made.cancelEdit()
        XCTAssertEqual(made.composer.editing, 1, "still the edit")
        XCTAssertEqual(made.composer.draft, "How far now?")
        center.receiveApplied(applied(try sentIndex(.tuneTurn), .tuneTurn, ["owner_message_id": .integer(4)]))
        try await pollBounded({ made.composer.editing == nil }, "the edit went")
        XCTAssertEqual(made.composer.draft, "Hello again", "the follow-up back whole")
        XCTAssertEqual(made.composer.quotes.map(\.quote), ["Two criteria left"])
        XCTAssertTrue(made.canCancelEdit)
    }

    /// Cancel Edit gives back the quotes the field held before the edit: none taken during the edit stays to ride
    /// the next follow-up, and the edit carries none of the earlier ones.
    func testCancelEditRestoresTheQuotes() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let made = try await openedWatchman(center)
        made.composer.draft = "And the deadline?"
        made.composer.addQuote("Two criteria left")
        made.keepDraft()
        made.beginEdit(try XCTUnwrap(made.conversation.messages.first))
        XCTAssertTrue(made.composer.quotes.isEmpty, "the edit carries none of the follow-up's quotes")
        made.composer.addQuote("A passage quoted while editing")
        made.cancelEdit()
        XCTAssertEqual(made.composer.draft, "And the deadline?")
        XCTAssertEqual(made.composer.quotes.map(\.quote), ["Two criteria left"])
        XCTAssertEqual(center.drafts.draft(Self.chat).quotes.map(\.quote), ["Two criteria left"])
    }

    // MARK: - A sheet reopened while an edit is on its way

    /// The sheet closed with an edit on its way and opened again (a second session on the same kept draft): the owner
    /// types a newer follow-up and quotes a passage, then the edit is refused. The kept edit sets aside the newer
    /// follow-up, never the first session's snapshot, and Cancel Edit brings it back.
    func testRefusedEditKeepsTheFollowUpTypedInTheReopenedSheet() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let made = try await openedWatchman(center)
        made.composer.draft = "And the deadline?"
        made.keepDraft()
        made.beginEdit(try XCTUnwrap(made.conversation.messages.first))
        made.composer.draft = "How far now?"
        made.send()
        try await pollBounded({ self.recorder.sent.contains { $0.kind == .tuneTurn } }, "tune_turn sent")
        let turn = try sentIndex(.tuneTurn)
        made.setVisible(false)

        let reopened = try await reopenedWatchman(center)
        XCTAssertNil(reopened.composer.editing)
        XCTAssertEqual(reopened.composer.draft, "And the deadline?")
        reopened.composer.draft = "And the budget?"
        reopened.composer.addQuote("Two criteria left")
        reopened.keepDraft()

        refuse(center, turn, .conflict, Self.staleLine)
        try await pollBounded({ center.drafts.draft(Self.chat).editing == 1 }, "kept as an edit")
        let kept = center.drafts.draft(Self.chat)
        XCTAssertEqual(kept.text, "How far now?")
        XCTAssertEqual(kept.beforeEdit?.text, "And the budget?", "the newer follow-up wins")
        XCTAssertEqual(kept.beforeEdit?.quotes.map(\.quote), ["Two criteria left"])
        try await pollBounded({ reopened.composer.editing == 1 }, "the reopened sheet edits")
        XCTAssertEqual(reopened.composer.draft, "How far now?")
        XCTAssertTrue(reopened.composer.quotes.isEmpty)

        reopened.cancelEdit()
        XCTAssertNil(reopened.composer.editing)
        XCTAssertEqual(reopened.composer.draft, "And the budget?")
        XCTAssertEqual(reopened.composer.quotes.map(\.quote), ["Two criteria left"])
        XCTAssertEqual(center.drafts.draft(Self.chat).text, "And the budget?")
        XCTAssertEqual(center.drafts.draft(Self.chat).quotes.map(\.quote), ["Two criteria left"])
    }

    /// The reopened sheet took the kept edit; the first session's send of that edit then applies and clears it. The
    /// reopened field leaves Edit mode with the follow-up back, so its next Send is a new turn.
    func testReopenedSheetLeavesTheEditTheFirstSessionApplied() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let (reopened, turn) = try await reopenedOnAKeptEdit(center)
        XCTAssertEqual(reopened.composer.editing, 1)
        XCTAssertEqual(reopened.composer.draft, "How far now?")

        center.receiveApplied(applied(turn, .tuneTurn, ["owner_message_id": .integer(4)]))
        try await pollBounded({ reopened.composer.editing == nil }, "Edit mode left")
        XCTAssertEqual(reopened.composer.draft, "And the deadline?")
        XCTAssertNil(center.drafts.draft(Self.chat).editing)
        XCTAssertNil(center.drafts.draft(Self.chat).beforeEdit)
        XCTAssertEqual(center.drafts.draft(Self.chat).text, "And the deadline?")
    }

    /// The same, but the owner began editing another message in the reopened sheet: that edit is not the applied one
    /// and stays.
    func testReopenedSheetKeepsItsOwnEditOfAnotherMessage() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let (reopened, turn) = try await reopenedOnAKeptEdit(center)
        let other = try XCTUnwrap(reopened.conversation.messages.first { $0.id == 5 })
        reopened.beginEdit(other)
        XCTAssertEqual(reopened.composer.editing, 5)

        center.receiveApplied(applied(turn, .tuneTurn, ["owner_message_id": .integer(4)]))
        try await pollBounded({ center.drafts.draft(Self.chat).editing == nil }, "the kept edit cleared")
        XCTAssertEqual(reopened.composer.editing, 5, "its own edit stays")
        XCTAssertEqual(reopened.composer.draft, other.text)
    }

    // MARK: - A kept edit is settled by its target (#3014 fix round 4)

    /// Cancel Edit of message 5 while the chat keeps an edit of message 1 this field let go: the kept edit's words stay,
    /// the field gets the follow-up, never reopens the edit of 1, and what it types next is that edit's follow-up.
    func testCancelEditOfAnotherMessageLeavesTheKeptEditAlone() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let made = try await openedOnAKeptEdit(center)
        made.beginEdit(try XCTUnwrap(made.conversation.messages.first { $0.id == 5 }))
        made.cancelEdit()
        XCTAssertNil(made.composer.editing, "the edit of 1 is not reopened")
        XCTAssertEqual(made.composer.draft, "And the deadline?")
        made.composer.draft = "And the budget?"
        made.keepDraft()
        let kept = center.drafts.draft(Self.chat)
        XCTAssertEqual(kept.editing, 1)
        XCTAssertEqual(kept.text, "How far now?", "the kept edit's words stay")
        XCTAssertEqual(kept.beforeEdit?.text, "And the budget?")
        XCTAssertNil(made.composer.editing)
    }

    /// The same with the edit of message 5 applied: the kept edit of 1 stays as it was and is not reopened.
    func testAppliedEditOfAnotherMessageLeavesTheKeptEditAlone() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let made = try await openedOnAKeptEdit(center)
        made.beginEdit(try XCTUnwrap(made.conversation.messages.first { $0.id == 5 }))
        made.composer.draft = "And then, really?"
        made.send()
        try await pollBounded({ self.recorder.sent.contains { $0.kind == .tuneTurn } }, "tune_turn sent")
        center.receiveApplied(applied(try sentIndex(.tuneTurn), .tuneTurn, ["owner_message_id": .integer(7)]))
        try await pollBounded({ made.composer.editing == nil && !made.composer.isSending }, "the edit of 5 went")
        XCTAssertEqual(made.composer.draft, "And the deadline?")
        let kept = center.drafts.draft(Self.chat)
        XCTAssertEqual(kept.editing, 1)
        XCTAssertEqual(kept.text, "How far now?")
        XCTAssertEqual(kept.beforeEdit?.text, "And the deadline?")
        XCTAssertNil(made.composer.editing, "the edit of 1 is not reopened")
    }

    /// An edit applied after its sheet closed is settled by its message: a follow-up typed in the reopened sheet that
    /// starts with the edit's words is not the edit, and stays whole.
    func testAppliedEditKeepsAFollowUpThatStartsWithItsWords() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let made = try await openedWatchman(center)
        made.beginEdit(try XCTUnwrap(made.conversation.messages.first))
        made.composer.draft = "How far now?"
        made.send()
        try await pollBounded({ self.recorder.sent.contains { $0.kind == .tuneTurn } }, "tune_turn sent")
        let turn = try sentIndex(.tuneTurn)
        made.setVisible(false)

        let reopened = try await reopenedWatchman(center)
        reopened.composer.draft = "How far now? And the budget?"
        reopened.keepDraft()
        center.receiveApplied(applied(turn, .tuneTurn, ["owner_message_id": .integer(4)]))
        try await pollBounded({ made.composer.editing == nil && !made.composer.isSending }, "the edit went")
        XCTAssertEqual(center.drafts.draft(Self.chat).text, "How far now? And the budget?")
        XCTAssertEqual(reopened.composer.draft, "How far now? And the budget?")
    }

    /// Text and a quote added after Send on an edit, then the sheet closed before the answer: once the edit applies
    /// they are the chat's follow-up, ahead of the one the edit set aside (CHAT-01).
    func testTextTypedAfterAnEditWasSentSurvivesTheClosedSheet() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let made = try await openedWatchman(center)
        made.composer.draft = "And the deadline?"
        made.keepDraft()
        made.beginEdit(try XCTUnwrap(made.conversation.messages.first))
        made.composer.draft = "How far now?"
        made.send()
        try await pollBounded({ self.recorder.sent.contains { $0.kind == .tuneTurn } }, "tune_turn sent")
        made.composer.draft = "How far now? Also the budget?"
        made.composer.addQuote("Two criteria left")
        made.setVisible(false)
        center.receiveApplied(applied(try sentIndex(.tuneTurn), .tuneTurn, ["owner_message_id": .integer(4)]))
        try await pollBounded({ made.composer.editing == nil && !made.composer.isSending }, "the edit went")
        let kept = center.drafts.draft(Self.chat)
        XCTAssertNil(kept.editing)
        XCTAssertEqual(kept.text, "Also the budget?\nAnd the deadline?")
        XCTAssertEqual(kept.quotes.map(\.quote), ["Two criteria left"])
    }

    /// The reopened sheet took the kept edit and the owner added to it; the first session's send of that edit then
    /// applies. The field leaves Edit mode and keeps the added words and quote, ahead of the follow-up (CHAT-01).
    func testReopenedSheetKeepsWhatItAddedToTheAppliedEdit() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let (reopened, turn) = try await reopenedOnAKeptEdit(center)
        reopened.composer.draft = "How far now? Plus the budget"
        reopened.composer.addQuote("Two criteria left")
        center.receiveApplied(applied(turn, .tuneTurn, ["owner_message_id": .integer(4)]))
        try await pollBounded({ reopened.composer.editing == nil }, "Edit mode left")
        XCTAssertEqual(reopened.composer.draft, "Plus the budget\nAnd the deadline?")
        XCTAssertEqual(reopened.composer.quotes.map(\.quote), ["Two criteria left"])
        let kept = center.drafts.draft(Self.chat)
        XCTAssertNil(kept.editing)
        XCTAssertEqual(kept.text, "Plus the budget\nAnd the deadline?")
        XCTAssertEqual(kept.quotes.map(\.quote), ["Two criteria left"])
    }

    // MARK: - One kept edit replaced by another (#3014 fix round 5)

    /// Sheet A took a relaunch's kept edit of 1, began an edit of 5, sent it and closed; sheet B opened and took the
    /// edit of 1, and the owner added to it; then A's edit of 5 was refused and kept. B stays on the edit it took with
    /// its words, and the replaced edit's stored words go ahead of the follow-up, so Cancel Edit still finds them.
    func testAReplacedKeptEditStaysInTheFieldThatTookIt() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let made = try await openedOnAKeptEdit(center)
        made.beginEdit(try XCTUnwrap(made.conversation.messages.first { $0.id == 5 }))
        made.composer.draft = "And then, really?"
        made.send()
        try await pollBounded({ self.recorder.sent.contains { $0.kind == .tuneTurn } }, "tune_turn sent")
        let turn = try sentIndex(.tuneTurn)
        made.setVisible(false)

        let reopened = try await reopenedWatchman(center, count: 4)
        try await pollBounded({ reopened.composer.editing == 1 }, "B took the edit of 1")
        reopened.composer.draft = "How far now? Plus the budget"
        refuse(center, turn, .conflict, Self.staleLine)
        try await pollBounded({ center.drafts.draft(Self.chat).editing == 5 }, "A's edit of 5 is kept")
        XCTAssertEqual(reopened.composer.editing, 1, "B stays on the edit it took")
        XCTAssertEqual(reopened.composer.draft, "How far now? Plus the budget")
        let kept = center.drafts.draft(Self.chat)
        XCTAssertEqual(kept.text, "And then, really?")
        XCTAssertEqual(kept.beforeEdit?.text, "How far now?\nAnd the deadline?", "the replaced edit's words are kept")

        reopened.cancelEdit()
        XCTAssertNil(reopened.composer.editing)
        XCTAssertEqual(reopened.composer.draft, "How far now?\nAnd the deadline?")
        XCTAssertEqual(center.drafts.draft(Self.chat).text, "And then, really?", "A's edit of 5 stays kept")
    }

    /// A relaunch keeps two records of one chat: an edit of 1, then an edit of 5, then a plain send. The edit of 5
    /// takes the slot with the edit of 1's words ahead of the follow-up, and the plain send joins the follow-up,
    /// never the edit's words.
    func testARelaunchKeepsAReplacedEditsWordsAndAPlainSendApart() {
        let drafts = ChatDraftStore()
        drafts.update(Self.chat) { $0.text = "And the deadline?" }
        drafts.restore(ChatDraft(text: "How far now?", editing: 1, notice: Self.staleLine), conversation: Self.chat, editApart: true)
        drafts.restore(ChatDraft(text: "And then, really?", editing: 5, notice: Self.staleLine), conversation: Self.chat,
                       editApart: true)
        var kept = drafts.draft(Self.chat)
        XCTAssertEqual(kept.editing, 5)
        XCTAssertEqual(kept.text, "And then, really?")
        XCTAssertEqual(kept.beforeEdit?.text, "How far now?\nAnd the deadline?")

        drafts.restore(ChatDraft(text: "Also the budget?", notice: Self.staleLine), conversation: Self.chat, editApart: true)
        kept = drafts.draft(Self.chat)
        XCTAssertEqual(kept.editing, 5, "the kept edit stays")
        XCTAssertEqual(kept.text, "And then, really?", "its words stay")
        XCTAssertEqual(kept.beforeEdit?.text, "Also the budget?\n\nHow far now?\nAnd the deadline?")
    }

    /// The field's applied edit settles it while a relaunch's kept edit of another message came back meanwhile: the
    /// settle's write gives the field that edit, and the edit's words and target stay together (the follow-up, with
    /// what was typed after Send, is set aside), so the next Send never replaces 5 with unrelated text.
    func testAnEditTakenWhileTheFieldSettlesKeepsItsTarget() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let made = try await openedWatchman(center, Self.record(messages: Self.messages() + [
            ChatFixture.message(5, "user", "And then?"), ChatFixture.message(6, "assistant", "Ship it")
        ]))
        made.composer.draft = "And the deadline?"
        made.keepDraft()
        made.beginEdit(try XCTUnwrap(made.conversation.messages.first))
        made.composer.draft = "How far now?"
        made.send()
        try await pollBounded({ self.recorder.sent.contains { $0.kind == .tuneTurn } }, "tune_turn sent")
        made.composer.draft = "How far now? Also the budget?"
        center.drafts.restore(ChatDraft(text: "And then, really?", editing: 5, notice: Self.staleLine), conversation: Self.chat,
                              editApart: true)
        center.receiveApplied(applied(try sentIndex(.tuneTurn), .tuneTurn, ["owner_message_id": .integer(7)]))
        try await pollBounded({ !made.composer.isSending && made.composer.editing == 5 }, "the edit of 5 took the field")
        XCTAssertEqual(made.composer.draft, "And then, really?", "the edit's words with its target")
        let kept = center.drafts.draft(Self.chat)
        XCTAssertEqual(kept.editing, 5)
        XCTAssertEqual(kept.text, "And then, really?")
        XCTAssertEqual(kept.beforeEdit?.text, "Also the budget?\nAnd the deadline?")

        made.cancelEdit()
        XCTAssertEqual(made.composer.draft, "Also the budget?\nAnd the deadline?")
    }

    /// A plain send of the follow-up, made while the chat keeps an edit this field let go, applied after the sheet
    /// closed: it leaves the follow-up, so it never comes back to be sent again, and the kept edit's words stay.
    func testAPlainSendAppliedAfterTheSheetClosedLeavesTheKeptEditAlone() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let made = try await openedOnAKeptEdit(center)
        made.beginEdit(try XCTUnwrap(made.conversation.messages.first { $0.id == 5 }))
        made.cancelEdit()
        made.composer.draft = "And the budget?"
        made.keepDraft()
        made.send()
        try await pollBounded({ self.recorder.sent.contains { $0.kind == .tuneTurn } }, "tune_turn sent")
        made.setVisible(false)
        XCTAssertEqual(center.drafts.draft(Self.chat).beforeEdit?.text, "And the budget?")
        center.receiveApplied(applied(try sentIndex(.tuneTurn), .tuneTurn, ["owner_message_id": .integer(7)]))
        try await pollBounded({ !made.composer.isSending }, "the send went")
        let kept = center.drafts.draft(Self.chat)
        XCTAssertEqual(kept.editing, 1)
        XCTAssertEqual(kept.text, "How far now?", "the kept edit's words stay")
        XCTAssertNil(kept.beforeEdit, "the sent follow-up left")
    }

    /// A queued message back unanswered in a field out of Edit mode, while the chat keeps an edit the field let go: its
    /// key is kept with the follow-up, and a sheet that takes the edit and cancels it sends that message under its key.
    func testAnUnansweredMessageKeepsItsKeyBesideAKeptEdit() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let made = try await openedOnAKeptEdit(center)
        made.beginEdit(try XCTUnwrap(made.conversation.messages.first { $0.id == 5 }))
        made.cancelEdit()
        made.composer.draft = ""
        made.composer.absorb(ChatComposerDraft(text: "Ping?", clientKey: "k-1"))
        made.keepDraft()
        var kept = center.drafts.draft(Self.chat)
        XCTAssertEqual(kept.text, "How far now?")
        XCTAssertEqual(kept.beforeEdit?.text, "Ping?")
        XCTAssertEqual(kept.beforeEdit?.clientKey, "k-1")
        made.setVisible(false)

        let reopened = try await reopenedWatchman(center, count: 4)
        try await pollBounded({ reopened.composer.editing == 1 }, "the reopened sheet took the edit")
        reopened.cancelEdit()
        XCTAssertEqual(reopened.composer.draft, "Ping?")
        XCTAssertEqual(reopened.composer.keptDraft.clientKey, "k-1", "Send repeats the key")
        kept = center.drafts.draft(Self.chat)
        XCTAssertEqual(kept.text, "Ping?")
        XCTAssertEqual(kept.clientKey, "k-1")
    }

    /// A kept edit's refusal is shown while the field is on that edit, and not once this session let the edit go.
    func testALetGoEditsRefusalIsNotShownOutOfEditMode() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let made = try await openedOnAKeptEdit(center)
        center.drafts.setNotice(Self.staleLine, conversation: Self.chat)
        XCTAssertEqual(made.notice, Self.staleLine)
        made.beginEdit(try XCTUnwrap(made.conversation.messages.first { $0.id == 5 }))
        made.cancelEdit()
        XCTAssertNil(made.composer.editing)
        XCTAssertNil(made.notice)
        XCTAssertEqual(center.drafts.draft(Self.chat).notice, Self.staleLine, "kept with its edit")
    }

    // MARK: - Kept edit, final wave (#3014)

    /// A queued message back after its screen went, while the chat keeps an edit: it joins the follow-up the edit set
    /// aside, with its own files, never the edit's words or tray, so Cancel Edit brings it back (CHAT-01).
    func testALateReturnBesideAKeptEditComesBackWithCancelEdit() throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let editFile = Self.file("edit")
        let returnedFile = Self.file("returned")
        center.drafts.update(Self.chat) { $0.attachments = [returnedFile] }
        let frozen = try XCTUnwrap(center.drafts.freezeStagedFiles(conversation: Self.chat))
        center.drafts.update(Self.chat) { $0.text = "And the deadline?" }
        center.drafts.restore(ChatDraft(text: "How far now?", attachments: [editFile], editing: 1), conversation: Self.chat,
                              editApart: true)
        // The returned message's frozen files are back ahead of the tray's (`restoreFrozenFiles`), then it returns.
        center.drafts.restoreFrozenFiles(frozen.key)
        center.keepLateReturn(ChatComposerDraft(text: "Ping?", hasShellFiles: true, frozenFileCount: 1,
                                                frozenFileKeys: [frozen.key], clientKey: "k-1"),
                              conversation: Self.chat, from: nil, keepsEditApart: true)
        var kept = center.drafts.draft(Self.chat)
        XCTAssertEqual(kept.editing, 1)
        XCTAssertEqual(kept.text, "How far now?", "the edit's words stay")
        XCTAssertEqual(kept.attachments, [editFile], "the edit's tray stays")
        XCTAssertEqual(kept.beforeEdit?.text, "Ping?\n\nAnd the deadline?")
        XCTAssertEqual(kept.beforeEdit?.attachments, [returnedFile])

        center.drafts.update(Self.chat) { $0.settleEdit(1) }
        kept = center.drafts.draft(Self.chat)
        XCTAssertNil(kept.editing)
        XCTAssertEqual(kept.text, "Ping?\n\nAnd the deadline?", "Cancel Edit brings the returned message back")
        XCTAssertEqual(kept.attachments.first, returnedFile)
    }

    /// A refused plain follow-up while the chat keeps an edit: its files wait with its text, apart from the edit's
    /// tray, and come back with it when the edit ends.
    func testARefusedFollowUpsFilesWaitWithItsText() {
        let drafts = ChatDraftStore()
        let editFile = Self.file("edit")
        let followFile = Self.file("follow")
        drafts.restore(ChatDraft(text: "How far now?", attachments: [editFile], editing: 1), conversation: Self.chat,
                       editApart: true)
        drafts.restore(ChatDraft(text: "Also the budget?", attachments: [followFile], notice: Self.staleLine),
                       conversation: Self.chat, editApart: true)
        var kept = drafts.draft(Self.chat)
        XCTAssertEqual(kept.editing, 1)
        XCTAssertEqual(kept.attachments, [editFile], "the edit's tray takes none of the follow-up's files")
        XCTAssertEqual(kept.beforeEdit?.text, "Also the budget?")
        XCTAssertEqual(kept.beforeEdit?.attachments, [followFile])

        drafts.update(Self.chat) { $0.settleEdit(1) }
        kept = drafts.draft(Self.chat)
        XCTAssertEqual(kept.text, "Also the budget?")
        XCTAssertEqual(kept.attachments, [followFile, editFile], "the follow-up's files come back with its text")
    }

    /// A plain follow-up sent from the sheet, which then closed; a refused edit of another message replaced the kept
    /// edit and put its words ahead of the follow-up. The send applied after: it leaves the follow-up by its key, so
    /// it is never sent again, and the replaced edit's words stay.
    func testASentFollowUpLeavesByItsKeyAfterAnEditWasReplaced() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let made = try await openedOnAKeptEdit(center)
        made.beginEdit(try XCTUnwrap(made.conversation.messages.first { $0.id == 5 }))
        made.cancelEdit()
        made.composer.draft = "And the budget?"
        made.keepDraft()
        made.send()
        try await pollBounded({ self.recorder.sent.contains { $0.kind == .tuneTurn } }, "tune_turn sent")
        made.setVisible(false)
        center.drafts.restore(ChatDraft(text: "And then, really?", editing: 5, notice: Self.staleLine), conversation: Self.chat,
                              editApart: true)
        XCTAssertEqual(center.drafts.draft(Self.chat).beforeEdit?.text, "How far now?\nAnd the budget?")
        center.receiveApplied(applied(try sentIndex(.tuneTurn), .tuneTurn, ["owner_message_id": .integer(7)]))
        try await pollBounded({ !made.composer.isSending }, "the send went")
        let kept = center.drafts.draft(Self.chat)
        XCTAssertEqual(kept.editing, 5)
        XCTAssertEqual(kept.text, "And then, really?")
        XCTAssertEqual(kept.beforeEdit?.text, "How far now?", "the sent follow-up left, the replaced edit's words stay")
    }

    /// The key-held message is taken out wherever a merge put it, and a rewritten one is left alone.
    func testAFollowUpCarryingAKeyedMessageSettlesByKey() {
        var draft = ChatDraft()
        draft.followUp = ChatDraftAside(text: "And the budget?", clientKey: "k-2")
            .after(ChatDraftAside(text: "How far now?"))
        XCTAssertNil(draft.clientKey, "merged: no longer that one message")
        draft.settleFollowUp(quoteIDs: [], clientKey: "k-other")
        XCTAssertEqual(draft.text, "How far now?\nAnd the budget?", "another key takes nothing")
        draft.settleFollowUp(quoteIDs: [], clientKey: "k-2")
        XCTAssertEqual(draft.text, "How far now?")
        XCTAssertNil(draft.carried)
    }

    /// Edit is off while a send of the field is on its way, as Cancel Edit is: its answer settles the field.
    func testEditIsOffWhileTheFieldsSendIsOnItsWay() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let made = try await openedWatchman(center, Self.record(messages: Self.messages()))
        made.composer.draft = "And the deadline?"
        made.send()
        try await pollBounded({ self.recorder.sent.contains { $0.kind == .tuneTurn } }, "tune_turn sent")
        XCTAssertTrue(made.composer.isSending)
        made.beginEdit(try XCTUnwrap(made.conversation.messages.first))
        XCTAssertNil(made.composer.editing, "no edit under a send on its way")
    }

    /// A record holding only its newest messages (`more`, Ruling F-485-2): the feed says so, and the top of the goal
    /// chat reads "Earlier messages are on your tower" instead of a Load button the phone could not answer; a whole
    /// record draws no line.
    func testARecordWithEarlierMessagesSaysTheyAreOnTheMac() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let made = try await openedWatchman(center, Self.record(more: true))
        XCTAssertEqual(made.conversation.feed?.hasMore, true)
        var context = made.feedContext(openURL: { _ in }, copy: { _ in })
        XCTAssertEqual(context.earlierLine, "Earlier messages are on your tower")
        XCTAssertFalse(context.hasEarlier, "no Load button")
        publish(center, Self.record(messages: Self.messages(replyStatus: "error", errorCode: "internal")))
        try await pollBounded({ made.conversation.feed?.hasMore == false }, "the whole record")
        context = made.feedContext(openURL: { _ in }, copy: { _ in })
        XCTAssertNil(context.earlierLine)
    }

    // MARK: - Kept edit, final wave round 2 (#3014)

    /// A key-held message leaves by where it sits, never by a first match of its text (C1): the same words inside
    /// other words, or a second copy, stay.
    func testAKeyHeldMessageLeavesByItsPlaceNotByAFirstMatch() {
        let carried = ChatDraftAside.Carried(key: "k-1", text: "yes", quoteIDs: [])
        XCTAssertEqual(ChatDraftAside.removing(carried, from: "yes, please\nyes"), "yes, please")

        var draft = ChatDraft()
        draft.followUp = ChatDraftAside(text: "yes", clientKey: "k-1").after(ChatDraftAside(text: "yes, please"))
        draft.settleFollowUp(quoteIDs: [], clientKey: "k-1")
        XCTAssertEqual(draft.text, "yes, please")

        // Words merged around it move its place: the keyed "yes" is the third line. Two lines read "yes", so neither
        // a first match ("maybe" would lose its "yes" line above) nor a lone whole line can find it; only the place.
        var moved = ChatDraft()
        moved.followUp = ChatDraftAside(text: "no")
            .after(ChatDraftAside(text: "yes", clientKey: "k-2"))
            .after(ChatDraftAside(text: "yes\nmaybe"))
        XCTAssertEqual(moved.text, "yes\nmaybe\nyes\nno")
        moved.settleFollowUp(quoteIDs: [], clientKey: "k-2")
        XCTAssertEqual(moved.text, "yes\nmaybe\nno")
    }

    /// The owner typed on the keyed message's line after the draft was kept (round 3): the message is no longer a
    /// line of its own, so its echo cuts nothing and the owner's words stay whole (CHAT-01).
    func testAKeyHeldMessageTheOwnerTypedOnStaysWhole() {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        center.drafts.update(Self.chat) {
            $0.followUp = ChatDraftAside(text: "ok", clientKey: "k-1").after(ChatDraftAside(text: "Ping?"))
        }
        center.keepDraft(Self.chat, text: "Ping?\nok then look", quotes: [])
        center.drafts.update(Self.chat) { $0.settleFollowUp(quoteIDs: [], clientKey: "k-1") }
        XCTAssertEqual(center.drafts.draft(Self.chat).text, "Ping?\nok then look")
        XCTAssertNil(center.drafts.draft(Self.chat).carried)
    }

    /// Words typed behind the kept message change the kept text, so its recorded place is dropped (round 5: no
    /// guessed fallback): the echo cuts nothing, and the sent "OK" stays in the field beside the owner's "Not OK".
    func testAKeyHeldMessageStaysWhenTheOwnerTypedBehindIt() {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        center.drafts.update(Self.chat) {
            $0.followUp = ChatDraftAside(text: "OK", clientKey: "k-1").after(ChatDraftAside(text: "Earlier"))
        }
        center.keepDraft(Self.chat, text: "Earlier\nOK\nNot OK", quotes: [])
        center.drafts.update(Self.chat) { $0.settleFollowUp(quoteIDs: [], clientKey: "k-1") }
        XCTAssertEqual(center.drafts.draft(Self.chat).text, "Earlier\nOK\nNot OK")
    }

    /// A line ended by CRLF is a line too (round 4): "\r\n" is one Character in Swift, so the last "OK" after it is
    /// the sent message's place, and the owner's first "OK" stays (CHAT-01).
    func testAKeyHeldMessageAfterACRLFLineLeavesFromItsOwnPlace() {
        let carried = ChatDraftAside.Carried(key: "k-1", text: "OK", quoteIDs: [])
        XCTAssertEqual(ChatDraftAside.removing(carried, from: "OK\nEarlier\r\nOK"), "OK\nEarlier")
    }

    /// A late return into an empty plain field leaves no stale place behind (round 4): the field's old carried
    /// message is gone with its text, so the echo of its key cuts nothing from the returned words (CHAT-01).
    func testALateReturnIntoAnEmptyFieldDropsTheStalePlace() {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        center.drafts.update(Self.chat) {
            $0.text = ""
            $0.carried = ChatDraftAside.Carried(key: "k-1", text: "OK", quoteIDs: [])
        }
        center.keepLateReturn(ChatComposerDraft(text: "Earlier\nOK"), conversation: Self.chat, from: nil)
        XCTAssertNil(center.drafts.draft(Self.chat).carried)
        center.drafts.update(Self.chat) { $0.settleFollowUp(quoteIDs: [], clientKey: "k-1") }
        XCTAssertEqual(center.drafts.draft(Self.chat).text, "Earlier\nOK")
    }

    /// A late return ahead of a field that holds a keyed message beside other words keeps that message's place: the
    /// return goes in front, so the place, counted from the end, still holds it, and its echo takes out only it.
    func testALateReturnAheadOfAFieldKeepsItsCarriedMessage() {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        center.drafts.update(Self.chat) {
            $0.followUp = ChatDraftAside(text: "OK", clientKey: "k-1").after(ChatDraftAside(text: "Earlier"))
        }
        center.keepLateReturn(ChatComposerDraft(text: "OK"), conversation: Self.chat, from: nil)
        XCTAssertEqual(center.drafts.draft(Self.chat).text, "OK\n\nEarlier\nOK")
        center.drafts.update(Self.chat) { $0.settleFollowUp(quoteIDs: [], clientKey: "k-1") }
        XCTAssertEqual(center.drafts.draft(Self.chat).text, "OK\n\nEarlier")
    }

    /// A changed kept text loses the recorded place: with two lines that read as the message, none is cut, never the
    /// owner's own line the stale place would point at.
    func testAChangedKeptTextLosesThePlaceAndCutsNothingAmbiguous() {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        center.drafts.update(Self.chat) {
            $0.followUp = ChatDraftAside(text: "OK", clientKey: "k-1").after(ChatDraftAside(text: "A"))
        }
        center.keepDraft(Self.chat, text: "A\nOK\nB\nOK", quotes: [])
        center.drafts.update(Self.chat) { $0.settleFollowUp(quoteIDs: [], clientKey: "k-1") }
        XCTAssertEqual(center.drafts.draft(Self.chat).text, "A\nOK\nB\nOK")
    }

    // MARK: - Kept edit, final wave round 5 (#3014): cut only at a verified place

    /// A late return fills an empty field (round 5, codex 1): the field's keyed "OK" went with its text, so the old
    /// key's echo has no verified place and cuts nothing; the returned "OK, please" stays whole (CHAT-01).
    func testALateReturnIntoAnEmptyFieldKeepsItsWordsWhenTheOldKeyEchoes() {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        center.drafts.update(Self.chat) {
            $0.text = ""
            $0.carried = ChatDraftAside.Carried(key: "k-1", text: "OK", quoteIDs: [])
        }
        center.keepLateReturn(ChatComposerDraft(text: "OK, please"), conversation: Self.chat, from: nil)
        center.drafts.update(Self.chat) { $0.settleFollowUp(quoteIDs: [], clientKey: "k-1") }
        XCTAssertEqual(center.drafts.draft(Self.chat).text, "OK, please")
    }

    /// The owner rewrote the carried "OK" into "OK then look" (its place is dropped) and pasted a line "OK" of their
    /// own (round 5, codex 2): with no verified place the echo cuts nothing, never the owner's pasted line (CHAT-01).
    func testARewrittenCarriedMessageCutsNothingBesideAPastedLine() {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        center.drafts.update(Self.chat) {
            $0.followUp = ChatDraftAside(text: "OK", clientKey: "k-1").after(ChatDraftAside(text: "Earlier"))
        }
        center.keepDraft(Self.chat, text: "OK\r\nEarlier\nOK then look", quotes: [])
        center.drafts.update(Self.chat) { $0.settleFollowUp(quoteIDs: [], clientKey: "k-1") }
        XCTAssertEqual(center.drafts.draft(Self.chat).text, "OK\r\nEarlier\nOK then look")
        XCTAssertNil(center.drafts.draft(Self.chat).carried, "the applied key is gone")
    }

    /// A main chat's recovered edit has no follow-up apart (C5): a message back after its screen went joins the
    /// field there, as it always did, and never waits out of sight.
    func testAMainChatLateReturnBesideARecoveredEditIsInTheField() {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        center.drafts.restore(ChatDraft(text: "How far now?", editing: 1), conversation: Self.chat)
        XCTAssertEqual(center.drafts.draft(Self.chat).editing, 1)
        center.keepLateReturn(ChatComposerDraft(text: "Ping?"), conversation: Self.chat, from: nil)
        let kept = center.drafts.draft(Self.chat)
        XCTAssertTrue(kept.text.contains("Ping?"), "the returned message is in the main composer: \(kept.text)")
        XCTAssertTrue(kept.text.contains("How far now?"))
    }

    /// A relaunch loaded the tray (the follow-up's file under a fresh id) before a refused follow-up came back beside
    /// the kept edit (I-1, C4): the tray keeps only the edit's file, and Cancel Edit shows the follow-up's file once.
    func testARelaunchedFollowUpsFilesLeaveTheEditTrayAndComeBackOnce() {
        let drafts = ChatDraftStore()
        let editFile = Self.file("edit")
        let followFile = Self.file("follow")
        var freshCopy = followFile
        freshCopy.id = "fresh-follow"
        drafts.restore(ChatDraft(text: "How far now?", attachments: [editFile], editing: 1), conversation: Self.chat,
                       editApart: true)
        drafts.update(Self.chat) { $0.attachments.append(freshCopy) }
        drafts.restore(ChatDraft(text: "Also the budget?", attachments: [followFile], notice: Self.staleLine),
                       conversation: Self.chat, editApart: true)
        XCTAssertEqual(drafts.draft(Self.chat).attachments, [editFile], "the edit never sends the follow-up's file")

        drafts.update(Self.chat) { $0.settleEdit(1) }
        let kept = drafts.draft(Self.chat)
        XCTAssertEqual(kept.attachments.filter { $0.file == followFile.file }.count, 1)
        XCTAssertEqual(kept.text, "Also the budget?")
    }

    /// The setter keeps one pill per file: a fresh-id copy of a follow-up's file in the tray goes (C4).
    func testTheFollowUpKeepsOnePillPerFile() {
        let followFile = Self.file("follow")
        var freshCopy = followFile
        freshCopy.id = "fresh-follow"
        var draft = ChatDraft(attachments: [freshCopy])
        draft.followUp = ChatDraftAside(text: "Also the budget?", attachments: [followFile])
        XCTAssertEqual(draft.attachments, [followFile])
    }

    /// A late return whose frozen set was already gone (`attachment_missing`) put no file back (C2, M-3): it takes
    /// none of the kept edit's tray, which a count of its files would have taken.
    func testALateReturnWithItsFilesGoneTakesNoneOfTheEditsTray() throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let editFile = Self.file("edit")
        center.drafts.update(Self.chat) { $0.attachments = [Self.file("queued")] }
        let frozen = try XCTUnwrap(center.drafts.freezeStagedFiles(conversation: Self.chat))
        center.drafts.discardFrozenFiles(frozen.key)
        center.drafts.restore(ChatDraft(text: "How far now?", attachments: [editFile], editing: 1), conversation: Self.chat,
                              editApart: true)
        center.drafts.restoreFrozenFiles(frozen.key)
        center.keepLateReturn(ChatComposerDraft(text: "Ping?", hasShellFiles: true, frozenFileCount: 1,
                                                frozenFileKeys: [frozen.key]),
                              conversation: Self.chat, from: nil, keepsEditApart: true)
        let kept = center.drafts.draft(Self.chat)
        XCTAssertEqual(kept.attachments, [editFile], "the edit's file stays in its tray")
        XCTAssertEqual(kept.beforeEdit?.attachments ?? [], [])
        XCTAssertEqual(kept.beforeEdit?.text, "Ping?")
    }

    /// A late return merged into a follow-up that is exactly an unanswered keyed message keeps that key (M-1): the
    /// message applying later leaves, and a Send after never sends it again.
    func testALateReturnKeepsTheFollowUpsKeyedMessage() {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        center.drafts.restore(ChatDraft(text: "How far now?", editing: 1), conversation: Self.chat, editApart: true)
        center.drafts.update(Self.chat) { $0.followUp = ChatDraftAside(text: "A", clientKey: "k-1") }
        center.keepLateReturn(ChatComposerDraft(text: "B"), conversation: Self.chat, from: nil, keepsEditApart: true)
        XCTAssertEqual(center.drafts.draft(Self.chat).beforeEdit?.text, "B\n\nA")
        center.drafts.update(Self.chat) { $0.settleFollowUp(quoteIDs: [], clientKey: "k-1") }
        XCTAssertEqual(center.drafts.draft(Self.chat).beforeEdit?.text, "B", "the applied message leaves, not resent")
    }

    /// The feed row offers no Edit while the field's send is on its way (C6), the same gate `beginEdit` keeps.
    func testTheRowOffersNoEditWhileTheFieldsSendIsOnItsWay() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let made = try await openedWatchman(center, Self.record(messages: Self.messages()))
        let message = try XCTUnwrap(made.conversation.messages.first)
        XCTAssertEqual(made.feedContext(openURL: { _ in }, copy: { _ in }).rowActions.canEdit?(message), true)
        made.composer.draft = "And the deadline?"
        made.send()
        try await pollBounded({ self.recorder.sent.contains { $0.kind == .tuneTurn } }, "tune_turn sent")
        XCTAssertTrue(made.composer.isSending)
        XCTAssertEqual(made.feedContext(openURL: { _ in }, copy: { _ in }).rowActions.canEdit?(message), false)
    }

    private static func file(_ name: String) -> ComposerAttachment {
        ComposerAttachment(id: name, name: "\(name).md", mime: "text/markdown", size: 1,
                           file: URL(fileURLWithPath: "/nonexistent/\(name).md"))
    }

    /// One session on two owner messages (1 and 5) with a follow-up, that took a kept edit of 1 (a relaunch's refusal).
    private func openedOnAKeptEdit(_ center: ChatsCenter) async throws -> InboxTuneSession {
        let record = Self.record(messages: Self.messages() + [
            ChatFixture.message(5, "user", "And then?"), ChatFixture.message(6, "assistant", "Ship it")
        ])
        let made = try await openedWatchman(center, record)
        made.composer.draft = "And the deadline?"
        made.keepDraft()
        center.drafts.restore(ChatDraft(text: "How far now?", editing: 1), conversation: Self.chat, editApart: true)
        try await pollBounded({ made.composer.editing == 1 }, "the field took the edit")
        XCTAssertEqual(made.composer.draft, "How far now?")
        return made
    }

    /// Two owner messages (1 and 5): an edit of 1 sent from a first session that then closes, kept as a recovered
    /// edit (as a relaunch's restore keeps one), and a second session opened on it.
    private func reopenedOnAKeptEdit(_ center: ChatsCenter) async throws -> (InboxTuneSession, Int) {
        let record = Self.record(messages: Self.messages() + [
            ChatFixture.message(5, "user", "And then?"), ChatFixture.message(6, "assistant", "Ship it")
        ])
        let made = try await openedWatchman(center, record)
        made.composer.draft = "And the deadline?"
        made.keepDraft()
        made.beginEdit(try XCTUnwrap(made.conversation.messages.first))
        made.composer.draft = "How far now?"
        made.send()
        try await pollBounded({ self.recorder.sent.contains { $0.kind == .tuneTurn } }, "tune_turn sent")
        let turn = try sentIndex(.tuneTurn)
        made.setVisible(false)
        center.drafts.restore(ChatDraft(text: "How far now?", editing: 1), conversation: Self.chat, editApart: true)
        let reopened = try await reopenedWatchman(center, count: record.feed.messages.count)
        try await pollBounded({ reopened.composer.editing == 1 }, "the reopened sheet took the edit")
        return (reopened, turn)
    }

    /// A second session of the same Watchman chat on screen (the sheet opened again), on chat 9.
    private func reopenedWatchman(_ center: ChatsCenter, count: Int = 2) async throws -> InboxTuneSession {
        let starts = { self.recorder.sent.filter { $0.kind == .watchmanChatStart }.count }
        let before = starts()
        let made = center.watchmanChat(sessionID: 412, targetID: 318, deviceID: Self.phone)
        made.setVisible(true)
        made.follow(Self.inputs())
        addTeardownBlock { @MainActor in made.setVisible(false) }
        try await pollBounded({ starts() > before }, "watchman_chat_start sent again")
        let index = try sentIndex(.watchmanChatStart)
        center.receiveApplied(applied(index, .watchmanChatStart, ["conversation_id": .integer(Self.chat)]))
        try await pollBounded({ made.conversation.conversationID == Self.chat && made.conversation.reachability == .connected }, "on chat 9")
        try await pollBounded({ made.conversation.messages.count == count }, "the record shows")
        return made
    }
}
