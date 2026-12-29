import ChatUI
import ChatWire
import WatchtowerChatText
import WatchtowerKit
import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// The phone half of CHAT-01 (spec §6.3, unified chat §6.3): the shared composer over `RelayChatClient` —
/// `chat_new` → uploads → `chat_turn`; the text stays in the composer until the turn is `applied`; a refused echo
/// (`conversation_busy`) leaves the text there with the reason.
@MainActor
final class ChatSendTests: XCTestCase {
    private var sleeper: TickSleeper!
    private var recorder: RecordingChatSender!

    override func setUp() async throws {
        sleeper = TickSleeper()
        recorder = RecordingChatSender()
    }

    override func tearDown() async throws {
        sleeper.cancelAll()
    }

    private func applied(_ index: Int, kind: ActionKind, result: [String: JSONValue]) -> ActionRequestPayload {
        var echo = ActionRequestPayload(id: RecordingChatSender.actionID(index), kind: kind, entityID: nil, createdAt: ChatFixture.now)
        echo.status = .applied
        echo.result = result
        return echo
    }

    /// A conversation screen's models over the center's client, the hub answering.
    private func screen(_ center: ChatsCenter, _ route: ChatRoute, gate: ChatsGateModel = ChatsGateModel(ChatFixture.inputs()))
        -> (ChatConversationModel, ChatComposerModel) {
        center.setGate(gate)
        return center.conversation(route)
    }

    func testTheOwnerBubbleStaysPendingUntilApplied() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let (_, composer) = screen(center, ChatRoute(id: 7))
        composer.draft = "Summarise the Q3 roadmap"
        let send = Task { await composer.send() }
        try await poll({ (try? self.recorder.params(ChatTurnParams.self).count) == 1 }, "turn sent")
        XCTAssertEqual(composer.draft, "Summarise the Q3 roadmap", "the text stays until applied")
        XCTAssertFalse(composer.canSend, "one send at a time")
        XCTAssertEqual(center.sending.pending[7]?.text, "Summarise the Q3 roadmap")
        XCTAssertEqual(center.sending.pending[7]?.isApplied, false)

        center.receiveApplied(applied(1, kind: .chatTurn, result: [
            "user_message_id": .integer(40), "assistant_message_id": .integer(41), "turn_id": .string("t")
        ]))
        await send.value
        XCTAssertEqual(composer.draft, "", "applied: the composer empties")
        XCTAssertEqual(center.sending.pending[7]?.isApplied, true)
        var snapshot = center.snapshot
        snapshot.feeds[7] = ChatFixture.entry(ChatFixture.feed(messages: [ChatFixture.message(40, "user", "Summarise the Q3 roadmap")]))
        center.apply(snapshot)
        XCTAssertNil(center.sending.pending[7], "the feed has the message: the pending send goes")
    }

    /// The screen is popped while its Send waits for the echo; once applied, the kept draft loses exactly that
    /// message and its key, and keeps what was typed after it.
    func testASendAppliedAfterThePopLeavesOnlyWhatFollowedIt() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let (_, composer) = screen(center, ChatRoute(id: 7))
        center.register(composer, for: 7)
        composer.draft = "Summarise the Q3 roadmap"
        let send = Task { await composer.send() }
        try await poll({ (try? self.recorder.params(ChatTurnParams.self).count) == 1 }, "turn sent")
        composer.draft = "Summarise the Q3 roadmap\n\nand Q4"
        composer.leave()
        center.keepDraft(7, text: composer.draft, quotes: composer.quotes, clientKey: composer.keptDraft.clientKey)
        center.receiveApplied(applied(1, kind: .chatTurn, result: [
            "user_message_id": .integer(40), "assistant_message_id": .integer(41), "turn_id": .string("t")
        ]))
        await send.value
        XCTAssertEqual(center.drafts.draft(7).text, "and Q4")
        XCTAssertNil(center.drafts.draft(7).clientKey)
        let (_, reopened) = screen(center, ChatRoute(id: 7))
        XCTAssertEqual(reopened.draft, "and Q4")
    }

    /// A file on its way to the hub, then the composer's Send of `text` on chat 7; returns once the turn is sent.
    private func sendWithAFile(_ center: ChatsCenter, _ composer: ChatComposerModel, uploaded: @escaping () -> [ChatAttachmentUploadPayload])
        async throws -> Task<Bool, Never> {
        XCTAssertNil(center.attach(data: Data("notes".utf8), fileName: "notes.md", conversation: 7))
        composer.draft = "Read this"
        let send = Task { await composer.send() }
        try await poll({ uploaded().count == 1 }, "upload sent")
        var echo = try XCTUnwrap(uploaded().first)
        echo.status = .applied
        echo.attachmentID = 501
        center.sending.receiveUpload(echo)
        try await poll({ (try? self.recorder.params(ChatTurnParams.self).count) == 1 }, "turn sent")
        return send
    }

    /// #3015: an applied send takes only its own files out of the draft; a pill added while it was on its way stays.
    func testAFileAddedDuringTheSendStaysOnceItIsApplied() async throws {
        var uploaded: [ChatAttachmentUploadPayload] = []
        let center = ChatFixture.center(recorder, sleeper: sleeper, uploads: ChatUploads { payload, _ in uploaded.append(payload) })
        let (_, composer) = screen(center, ChatRoute(id: 7))
        let send = try await sendWithAFile(center, composer) { uploaded }
        XCTAssertNil(center.attach(data: Data("later".utf8), fileName: "later.md", conversation: 7))
        center.receiveApplied(applied(1, kind: .chatTurn, result: ["user_message_id": .integer(5)]))
        await send.value
        XCTAssertEqual(center.drafts.draft(7).attachments.map(\.name), ["later.md"], "the later pill stays, the sent one goes")
        XCTAssertEqual(center.drafts.draft(7).attachments.first?.state, .ready)
    }

    /// #3015: the hub no longer holds a file the main chat's turn names (`attachment_missing`): the sent pills go
    /// with the Watchman chat's line, the text stays, a pill added during the send stays.
    func testMissingFilesDropTheSentPillsKeepTheText() async throws {
        var uploaded: [ChatAttachmentUploadPayload] = []
        let center = ChatFixture.center(recorder, sleeper: sleeper, uploads: ChatUploads { payload, _ in uploaded.append(payload) })
        let (_, composer) = screen(center, ChatRoute(id: 7))
        let send = try await sendWithAFile(center, composer) { uploaded }
        XCTAssertNil(center.attach(data: Data("later".utf8), fileName: "later.md", conversation: 7))
        var snapshot = center.snapshot
        snapshot.failures = [RecordingChatSender.actionID(1): ChatActionFailure(reason: .attachmentMissing, message: "An attached file is gone")]
        center.apply(snapshot)
        await send.value
        XCTAssertEqual(composer.draft, "Read this", "the text comes back")
        XCTAssertEqual(composer.line, TuneChatClient.filesExpiredLine)
        XCTAssertEqual(center.drafts.draft(7).attachments.map(\.name), ["later.md"])
    }

    /// #3015: a new chat's first turn refused as `attachment_missing` drops the pills from the chat the draft moved to.
    func testMissingFilesOnANewChatDropThePillsWhereTheDraftMoved() async throws {
        var uploaded: [ChatAttachmentUploadPayload] = []
        let center = ChatFixture.center(recorder, sleeper: sleeper, uploads: ChatUploads { payload, _ in uploaded.append(payload) })
        let (_, composer) = screen(center, .new)
        XCTAssertNil(center.attach(data: Data("notes".utf8), fileName: "notes.md", conversation: 0))
        composer.draft = "Read this"
        let send = Task { await composer.send() }
        try await poll({ !((try? self.recorder.params(ChatNewParams.self)) ?? []).isEmpty }, "chat_new")
        center.receiveApplied(applied(1, kind: .chatNew, result: ["conversation_id": .integer(88)]))
        try await poll({ uploaded.count == 1 }, "upload sent")
        var echo = try XCTUnwrap(uploaded.first)
        echo.status = .applied
        echo.attachmentID = 501
        center.sending.receiveUpload(echo)
        try await poll({ (try? self.recorder.params(ChatTurnParams.self).count) == 1 }, "turn sent")
        var snapshot = center.snapshot
        snapshot.failures = [RecordingChatSender.actionID(2): ChatActionFailure(reason: .attachmentMissing, message: "gone")]
        center.apply(snapshot)
        await send.value
        XCTAssertEqual(composer.line, TuneChatClient.filesExpiredLine)
        XCTAssertTrue(center.drafts.draft(88).attachments.isEmpty)
        XCTAssertTrue(center.drafts.draft(0).attachments.isEmpty)
    }

    /// #3015: a draft takes at most 32 files, the 33rd refused with the cap's line; a draft over the cap (a queued
    /// message's files back beside newer ones) is refused at Send, nothing uploaded.
    func testADraftHoldsAtMostThirtyTwoFiles() async throws {
        var uploaded: [ChatAttachmentUploadPayload] = []
        let center = ChatFixture.center(recorder, sleeper: sleeper, uploads: ChatUploads { payload, _ in uploaded.append(payload) })
        for index in 1...ComposerAttachment.fileLimit {
            XCTAssertNil(center.attach(data: Data("n\(index)".utf8), fileName: "n\(index).md", conversation: 7))
        }
        XCTAssertEqual(center.attach(data: Data("x".utf8), fileName: "x.md", conversation: 7), ComposerAttachment.fileLimitNotice)
        XCTAssertEqual(center.drafts.draft(7).attachments.count, 32)
        XCTAssertEqual(ComposerAttachment.fileLimitNotice, "Up to 32 files")

        let extra = ComposerAttachment(
            id: "extra", name: "extra.md", mime: "text/markdown", size: 1, file: URL(fileURLWithPath: "/nonexistent/extra.md")
        )
        center.drafts.update(7) { $0.attachments.append(extra) }
        let (_, composer) = screen(center, ChatRoute(id: 7))
        composer.draft = "Read these"
        await composer.send()
        XCTAssertEqual(composer.line, ComposerAttachment.fileLimitNotice)
        XCTAssertEqual(composer.draft, "Read these")
        XCTAssertTrue(uploaded.isEmpty, "nothing goes")
        XCTAssertTrue(try recorder.params(ChatTurnParams.self).isEmpty)
    }

    func testABusyRefusalPutsTheTextBackWithTheReason() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let (_, composer) = screen(center, ChatRoute(id: 7))
        composer.addQuote("the SSO deadline")
        composer.draft = "When?"
        let send = Task { await composer.send() }
        try await poll({ (try? self.recorder.params(ChatTurnParams.self).count) == 1 }, "turn sent")
        let sent = try XCTUnwrap(try recorder.params(ChatTurnParams.self).first)
        XCTAssertEqual(sent.text, ChatQuoteReply.compose(quotes: [ChatQuoteDraft(quote: "the SSO deadline", comment: "")], typed: "When?"))

        var snapshot = center.snapshot
        snapshot.failures = [RecordingChatSender.actionID(1): ChatActionFailure(
            reason: .conversationBusy, message: "This chat is answering on the Mac."
        )]
        center.apply(snapshot)
        await send.value
        XCTAssertEqual(composer.draft, "When?")
        XCTAssertEqual(composer.quotes.map(\.quote), ["the SSO deadline"])
        XCTAssertEqual(composer.line, "This chat is answering on the Mac.", "the hub's own reason")
        XCTAssertNil(center.sending.pending[7], "no pending send for a refused one")
        XCTAssertEqual(center.drafts.draft(7).text, "", "the composer keeps the text, not the draft store")
    }

    func testANewChatCreatesThenUploadsThenSends() async throws {
        var uploaded: [ChatAttachmentUploadPayload] = []
        let uploads = ChatUploads { payload, _ in uploaded.append(payload) }
        let center = ChatFixture.center(recorder, sleeper: sleeper, uploads: uploads)
        let (conversation, composer) = screen(center, .new)
        XCTAssertNil(center.attach(data: Data("notes".utf8), fileName: "notes.md", conversation: 0))
        composer.routing = ChatRouting(mode: "pinned", provider: "claude", model: "opus")
        composer.draft = "Read this"
        let send = Task { await composer.send() }
        try await poll({ !((try? self.recorder.params(ChatNewParams.self)) ?? []).isEmpty }, "chat_new")
        XCTAssertEqual(try recorder.params(ChatNewParams.self).first?.routing, ChatRouting(mode: "pinned", provider: "claude", model: "opus"))
        center.receiveApplied(applied(1, kind: .chatNew, result: ["conversation_id": .integer(88)]))
        try await poll({ uploaded.count == 1 }, "upload sent")
        XCTAssertEqual(uploaded.first?.conversationID, 88)
        XCTAssertEqual(conversation.conversationID, 88, "the screen follows the new chat")
        XCTAssertTrue(try recorder.params(ChatTurnParams.self).isEmpty, "the turn waits for the upload")

        var echo = try XCTUnwrap(uploaded.first)
        echo.status = .applied
        echo.attachmentID = 501
        center.sending.receiveUpload(echo)
        try await poll({ (try? self.recorder.params(ChatTurnParams.self).count) == 1 }, "turn sent")
        XCTAssertEqual(try recorder.params(ChatTurnParams.self).first?.attachmentIDs, [501])
        XCTAssertEqual(try recorder.params(ChatTurnParams.self).first?.conversationID, 88)
        center.receiveApplied(applied(2, kind: .chatTurn, result: ["user_message_id": .integer(5)]))
        await send.value
        XCTAssertEqual(composer.draft, "")
    }

    /// I1: once the new chat exists, its draft is the chat's: the next New chat opens empty.
    func testANewChatsDraftMovesToItsChat() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let (_, composer) = screen(center, .new)
        composer.draft = "Hello"
        center.keepDraft(0, text: "Hello", quotes: [])
        let send = Task { await composer.send() }
        try await poll({ !((try? self.recorder.params(ChatNewParams.self)) ?? []).isEmpty }, "chat_new")
        center.receiveApplied(applied(1, kind: .chatNew, result: ["conversation_id": .integer(88)]))
        try await poll({ (try? self.recorder.params(ChatTurnParams.self).count) == 1 }, "turn sent")
        center.receiveApplied(applied(2, kind: .chatTurn, result: ["user_message_id": .integer(5)]))
        await send.value
        XCTAssertEqual(center.drafts.draft(0).text, "")
        let (_, next) = center.conversation(.new)
        XCTAssertEqual(next.draft, "", "a second new chat starts empty")
    }

    /// The Chats tab's navigation with the adoption `ChatsTabView` wires, over `center`.
    private func navigation(_ center: ChatsCenter) -> AppNavigation {
        let navigation = AppNavigation()
        center.onNewChatCreated = { [weak navigation] id in navigation?.adoptNewChat(id) }
        return navigation
    }

    /// A New chat's first send (with a file unless `withFile` is false), waiting for `chat_new`; the New chat screen
    /// is the one on display.
    private func newChatWaiting(
        _ center: ChatsCenter, _ navigation: AppNavigation, withFile: Bool = true
    ) async throws -> (ChatComposerModel, Task<Bool, Never>) {
        ChatsTabView.openNewChat(navigation, center: center)
        let (_, composer) = screen(center, .new)
        if withFile { XCTAssertNil(center.attach(data: Data("notes".utf8), fileName: "notes.md", conversation: 0)) }
        composer.draft = "From A"
        center.keepDraft(0, text: "From A", quotes: [])
        let send = Task { await composer.send() }
        try await poll({ !((try? self.recorder.params(ChatNewParams.self)) ?? []).isEmpty }, "chat_new")
        return (composer, send)
    }

    /// The applied echo of the one `chat_turn` sent, by its place among the actions (an adopted screen's feed
    /// requests may come before it).
    private func applyTurn(_ center: ChatsCenter) throws {
        let index = try XCTUnwrap(recorder.sent.lastIndex { $0.kind == .chatTurn })
        center.receiveApplied(applied(index + 1, kind: .chatTurn, result: ["user_message_id": .integer(5)]))
    }

    /// One New chat at a time (review round 3): New chat while the first send waits for `chat_new` shows that chat
    /// — the same screen (its key), no second composer.
    func testNewChatWhileTheFirstSendWaitsShowsThatChat() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let navigation = navigation(center)
        let (_, send) = try await newChatWaiting(center, navigation)
        let key = navigation.chatScreenKey(.new)
        navigation.listOverlay.insert(.chats)
        ChatsTabView.openNewChat(navigation, center: center)
        XCTAssertEqual(navigation.chatsPath, [ChatRoute.new])
        XCTAssertEqual(navigation.chatScreenKey(.new), key, "the waiting New chat's screen, not a fresh one")
        XCTAssertFalse(navigation.listOverlay.contains(.chats), "the list overlay steps aside for it")
        center.receiveApplied(applied(1, kind: .chatNew, result: ["conversation_id": .integer(88)]))
        sleeper.cancelAll()
        send.cancel()
    }

    /// The waiting `chat_new` refused: the text and its file are back for the New chat (CHAT-01), and New chat then
    /// opens a fresh screen again.
    func testARefusedNewChatGivesTheDraftBackAndNewChatWorksAgain() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let navigation = navigation(center)
        let (composer, send) = try await newChatWaiting(center, navigation)
        center.composerAppeared(composer)
        ChatsTabView.openNewChat(navigation, center: center)
        let key = navigation.chatScreenKey(.new)

        var snapshot = center.snapshot
        snapshot.failures = [RecordingChatSender.actionID(1): ChatActionFailure(reason: nil, message: "No room on the Mac.")]
        center.apply(snapshot)
        await send.value
        XCTAssertEqual(composer.draft, "From A", "the text is back in the composer")
        XCTAssertEqual(composer.line, "No room on the Mac.", "the reason on the chat that sent")
        XCTAssertNil(center.drafts.draft(0).notice, "said once, by the composer on screen")
        XCTAssertEqual(center.drafts.draft(0).attachments.map(\.name), ["notes.md"], "its file with it")
        XCTAssertNil(center.sending.pending[0])
        XCTAssertEqual(navigation.chatsPath, [ChatRoute.new])
        ChatsTabView.openNewChat(navigation, center: center)
        XCTAssertNotEqual(navigation.chatScreenKey(.new), key, "New chat works as before once the send is over")
    }

    /// The waiting `chat_new` lost after the patience goes again under the same key; New chat in between shows it,
    /// and the chat that comes of it takes A's text and file only.
    func testALostNewChatResentTakesOnlyItsOwnDraft() async throws {
        var uploaded: [ChatAttachmentUploadPayload] = []
        let center = ChatFixture.center(recorder, sleeper: sleeper, uploads: ChatUploads { payload, _ in uploaded.append(payload) })
        let navigation = navigation(center)
        let (composer, send) = try await newChatWaiting(center, navigation)
        composer.conversation.start()
        defer { composer.conversation.stop() }
        try await poll({ self.sleeper.requested.contains(ChatSendCoordinator.echoPatience) }, "patience")
        sleeper.tick()
        try await poll({ (try? self.recorder.params(ChatNewParams.self).count) == 2 }, "chat_new sent again")
        let news = try recorder.params(ChatNewParams.self)
        XCTAssertEqual(news[0].clientKey, news[1].clientKey, "the same send")
        let key = navigation.chatScreenKey(.new)
        ChatsTabView.openNewChat(navigation, center: center)
        XCTAssertEqual(navigation.chatScreenKey(.new), key, "the resent New chat is still the one shown")

        let resent = try XCTUnwrap(recorder.sent.lastIndex { $0.kind == .chatNew })
        center.receiveApplied(applied(resent + 1, kind: .chatNew, result: ["conversation_id": .integer(88)]))
        try await pollBounded({ uploaded.count == 1 }, "upload sent")
        var echo = try XCTUnwrap(uploaded.first)
        echo.status = .applied
        echo.attachmentID = 501
        center.sending.receiveUpload(echo)
        try await pollBounded({ (try? self.recorder.params(ChatTurnParams.self).count) == 1 }, "turn sent")
        let turn = try XCTUnwrap(try recorder.params(ChatTurnParams.self).first)
        XCTAssertEqual(turn.conversationID, 88)
        XCTAssertEqual(turn.text, "From A")
        XCTAssertEqual(turn.attachmentIDs, [501], "A's file only")
        XCTAssertEqual(uploaded.count, 1)
        XCTAssertEqual(navigation.chatsPath, [ChatRoute(id: 88)])
        try applyTurn(center)
        await send.value
    }

    /// The uploads the hub gets, refusing a file whose plaintext is gone as the real ledger does (it reads the file):
    /// a resend that uploads a sent file again fails here (review round 5).
    private func readingUploads(_ uploaded: @escaping (ChatAttachmentUploadPayload) -> Void) -> ChatUploads {
        ChatUploads { payload, file in
            guard FileManager.default.fileExists(atPath: file.path) else { throw ChatUploadUnavailable() }
            uploaded(payload)
        }
    }

    /// The applied echo of upload `index` (from 0), as attachment `id`.
    private func applyUpload(_ center: ChatsCenter, _ uploaded: [ChatAttachmentUploadPayload], _ index: Int, id: Int64) throws {
        var echo = try XCTUnwrap(uploaded.indices.contains(index) ? uploaded[index] : nil)
        echo.status = .applied
        echo.attachmentID = id
        center.sending.receiveUpload(echo)
    }

    /// Ends the `chat_turn` waiting now with the patience (the `patience`-th echo wait of the test, counting the
    /// uploads' and `chat_new`'s): the outbox takes it back as lost.
    private func loseTurn(_ turns: Int, patience: Int) async throws {
        try await pollBounded({ (try? self.recorder.params(ChatTurnParams.self).count) == turns }, "turn \(turns) sent")
        try await pollBounded(
            { self.sleeper.requested.filter { $0 == ChatSendCoordinator.echoPatience }.count == patience }, "turn \(turns) waits"
        )
        sleeper.tick()
    }

    /// C1 (review round 5): a saved chat's file uploaded, its `chat_turn` lost: the resend names the uploaded
    /// attachment and uploads nothing again (the plaintext is gone).
    func testALostTurnResentCarriesTheUploadedFile() async throws {
        var uploaded: [ChatAttachmentUploadPayload] = []
        let center = ChatFixture.center(recorder, sleeper: sleeper, uploads: readingUploads { uploaded.append($0) })
        let (conversation, composer) = screen(center, ChatRoute(id: 7))
        conversation.start()
        defer { conversation.stop() }
        let send = try await sendWithAFile(center, composer) { uploaded }
        XCTAssertEqual(center.drafts.draft(7).attachments.first?.state, .uploaded(501))
        try await loseTurn(1, patience: 2)
        try await pollBounded({ (try? self.recorder.params(ChatTurnParams.self).count) == 2 }, "resent")
        let turns = try recorder.params(ChatTurnParams.self)
        XCTAssertEqual(turns[0].clientKey, turns[1].clientKey, "the same send")
        XCTAssertEqual(turns[1].attachmentIDs, [501], "the uploaded file rides the resend")
        XCTAssertEqual(uploaded.count, 1, "no second upload")
        try applyTurn(center)
        let applied = await send.value
        XCTAssertTrue(applied)
        XCTAssertTrue(center.drafts.draft(7).attachments.isEmpty, "sent: the pill goes")
    }

    /// C1 on a New chat (review round 5): `chat_new` and the upload applied, the first `chat_turn` lost: the resend
    /// goes to the created chat with the uploaded id, and nothing is uploaded again.
    func testANewChatsLostTurnResentCarriesTheUploadedFile() async throws {
        var uploaded: [ChatAttachmentUploadPayload] = []
        let center = ChatFixture.center(recorder, sleeper: sleeper, uploads: readingUploads { uploaded.append($0) })
        let navigation = navigation(center)
        let (composer, send) = try await newChatWaiting(center, navigation)
        composer.conversation.start()
        defer { composer.conversation.stop() }
        center.receiveApplied(applied(1, kind: .chatNew, result: ["conversation_id": .integer(88)]))
        try await pollBounded({ uploaded.count == 1 }, "upload sent")
        try applyUpload(center, uploaded, 0, id: 501)
        try await loseTurn(1, patience: 3)
        try await pollBounded({ (try? self.recorder.params(ChatTurnParams.self).count) == 2 }, "resent")
        let turns = try recorder.params(ChatTurnParams.self)
        XCTAssertEqual(turns[1].clientKey, turns[0].clientKey)
        XCTAssertEqual(turns[1].conversationID, 88, "the resend goes to the created chat")
        XCTAssertEqual(turns[1].attachmentIDs, [501], "with the uploaded file")
        XCTAssertEqual(uploaded.count, 1, "no second upload")
        XCTAssertEqual(try recorder.params(ChatNewParams.self).count, 1, "no second chat")
        try applyTurn(center)
        let applied = await send.value
        XCTAssertTrue(applied)
    }

    /// I1 (review round 5): a New chat's `chat_turn` refused after `chat_new` was applied and its screen was left:
    /// the reason waits on the created chat, where its text and files went; the next New chat shows none.
    func testARefusedTurnOfALeftNewChatKeepsItsReasonOnTheCreatedChat() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let navigation = navigation(center)
        let (composer, send) = try await newChatWaiting(center, navigation, withFile: false)
        center.composerAppeared(composer)
        navigation.open(ChatRoute(id: 7), in: .chats)
        center.composerDisappeared(composer)
        composer.leave()
        center.receiveApplied(applied(1, kind: .chatNew, result: ["conversation_id": .integer(88)]))
        try await pollBounded({ (try? self.recorder.params(ChatTurnParams.self).count) == 1 }, "turn sent")
        let turn = try XCTUnwrap(recorder.sent.lastIndex { $0.kind == .chatTurn })
        var snapshot = center.snapshot
        snapshot.failures = [RecordingChatSender.actionID(turn + 1): ChatActionFailure(reason: nil, message: "No room on the Mac.")]
        center.apply(snapshot)
        let applied = await send.value
        XCTAssertFalse(applied)
        XCTAssertEqual(center.drafts.draft(88).notice, "No room on the Mac.", "the reason is on the created chat")
        XCTAssertEqual(center.drafts.draft(88).text, "From A", "with its text (CHAT-01)")
        XCTAssertNil(center.drafts.draft(0).notice, "nothing on the New chat draft")
        XCTAssertFalse(center.isNewChatUnfinished)
        ChatsTabView.openNewChat(navigation, center: center)
        let (_, next) = center.conversation(.new)
        XCTAssertEqual(next.draft, "", "the next New chat is empty")
        XCTAssertNil(center.drafts.draft(0).notice, "and shows no reason")
    }

    /// Final review C6: the same refusal as `attachment_missing` leaves the expired-files line on the created chat.
    func testAMissingFilesRefusalOfALeftNewChatKeepsItsLineOnTheCreatedChat() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let navigation = navigation(center)
        let (composer, send) = try await newChatWaiting(center, navigation, withFile: false)
        center.composerAppeared(composer)
        navigation.open(ChatRoute(id: 7), in: .chats)
        center.composerDisappeared(composer)
        composer.leave()
        center.receiveApplied(applied(1, kind: .chatNew, result: ["conversation_id": .integer(88)]))
        try await pollBounded({ (try? self.recorder.params(ChatTurnParams.self).count) == 1 }, "turn sent")
        let turn = try XCTUnwrap(recorder.sent.lastIndex { $0.kind == .chatTurn })
        var snapshot = center.snapshot
        snapshot.failures = [RecordingChatSender.actionID(turn + 1): ChatActionFailure(reason: .attachmentMissing, message: "gone")]
        center.apply(snapshot)
        let applied = await send.value
        XCTAssertFalse(applied)
        XCTAssertEqual(center.drafts.draft(88).notice, TuneChatClient.filesExpiredLine, "the line is on the created chat")
        XCTAssertNil(center.drafts.draft(0).notice, "nothing on the New chat draft")
    }

    /// I2 (review round 5): `ChatUI` gave up on a lost turn; Send again (the same text, so the same key) after a pill
    /// was removed and another added carries exactly the tray as it is now.
    func testASendAfterGivingUpCarriesTheCurrentTray() async throws {
        var uploaded: [ChatAttachmentUploadPayload] = []
        let center = ChatFixture.center(recorder, sleeper: sleeper, uploads: readingUploads { uploaded.append($0) })
        let (conversation, composer) = screen(center, ChatRoute(id: 7))
        conversation.start()
        defer { conversation.stop() }
        let send = try await sendWithAFile(center, composer) { uploaded }
        try await loseTurn(1, patience: 2)
        try await loseTurn(2, patience: 3)
        try await pollBounded({ self.sleeper.requested.contains(ChatConversationModel.reconnectPatience) }, "waits to reconnect")
        sleeper.tick()
        let gaveUp = await send.value
        XCTAssertFalse(gaveUp, "given up")
        XCTAssertEqual(composer.draft, "Read this", "the text stays (CHAT-01)")

        let sent = try XCTUnwrap(center.drafts.draft(7).attachments.first)
        center.removeAttachment(sent.id, conversation: 7)
        XCTAssertNil(center.attach(data: Data("new".utf8), fileName: "new.md", conversation: 7))
        let again = Task { await composer.send() }
        try await pollBounded({ uploaded.count == 2 }, "the added file uploaded")
        XCTAssertEqual(uploaded[1].name, "new.md")
        try applyUpload(center, uploaded, 1, id: 502)
        try await pollBounded({ (try? self.recorder.params(ChatTurnParams.self).count) == 3 }, "sent again")
        let turns = try recorder.params(ChatTurnParams.self)
        XCTAssertEqual(turns[2].clientKey, turns[0].clientKey, "ChatUI reuses the key of the unchanged text")
        XCTAssertEqual(turns[2].attachmentIDs, [502], "the tray as it is: the added file, not the removed one")
        try applyTurn(center)
        let applied = await again.value
        XCTAssertTrue(applied)
    }

    /// One New chat at a time (review round 4, N1; final review F1): with another chat open while a New chat's first
    /// send waits for `chat_new`, New chat takes the owner back to that waiting chat — its own generation, no fresh
    /// New chat — where a screen built again holds Send and says why; once saved, that chat is the saved one.
    func testNewChatOverAnotherChatOpensTheWaitingOne() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let navigation = navigation(center)
        let (composer, send) = try await newChatWaiting(center, navigation, withFile: false)
        let key = navigation.chatScreenKey(.new)
        navigation.open(ChatRoute(id: 7), in: .chats)
        navigation.listOverlay.insert(.chats)
        ChatsTabView.openNewChat(navigation, center: center)
        XCTAssertEqual(navigation.chatsPath, [ChatRoute.new], "the waiting New chat on display")
        XCTAssertEqual(navigation.chatScreenKey(.new), key, "no fresh New chat built")
        XCTAssertFalse(navigation.listOverlay.contains(.chats), "the list overlay steps aside for it")
        XCTAssertEqual(
            center.hold(.new, nil, composerSending: false, host: .mac), ChatText.waitingForHub(.mac),
            "a screen built there holds Send and says why")

        center.receiveApplied(applied(1, kind: .chatNew, result: ["conversation_id": .integer(88)]))
        try await pollBounded({ composer.conversation.conversationID == 88 }, "saved")
        XCTAssertEqual(navigation.chatsPath, [ChatRoute(id: 88)], "the chat on display is the saved one")
        XCTAssertFalse(center.isNewChatUnfinished, "saved: New chat opens a fresh one again")
        ChatsTabView.openNewChat(navigation, center: center)
        XCTAssertEqual(navigation.chatsPath, [ChatRoute.new])
        XCTAssertNotEqual(navigation.chatScreenKey(.new), key)
        XCTAssertEqual(center.conversation(.new).1.draft, "", "the sent text went with its chat")
        try await pollBounded({ (try? self.recorder.params(ChatTurnParams.self).count) == 1 }, "turn sent")
        try applyTurn(center)
        await send.value
    }

    /// The waiting `chat_new` refused after its screen was left for another chat: New chat is back, and the next
    /// New chat screen has the text, the file and the reason (CHAT-01).
    func testARefusedNewChatLeftForAnotherChatGivesItAllBack() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let navigation = navigation(center)
        let (composer, send) = try await newChatWaiting(center, navigation)
        center.composerAppeared(composer)
        navigation.open(ChatRoute(id: 7), in: .chats)
        center.composerDisappeared(composer)
        composer.leave()
        XCTAssertTrue(center.isNewChatUnfinished)

        var snapshot = center.snapshot
        snapshot.failures = [RecordingChatSender.actionID(1): ChatActionFailure(reason: nil, message: "No room on the Mac.")]
        center.apply(snapshot)
        await send.value
        XCTAssertEqual(composer.line, "No room on the Mac.", "the reason on the composer that sent")
        XCTAssertFalse(center.isNewChatUnfinished, "refused: New chat opens a fresh one")
        ChatsTabView.openNewChat(navigation, center: center)
        XCTAssertEqual(navigation.chatsPath, [ChatRoute.new])
        let (_, next) = center.conversation(.new)
        XCTAssertEqual(next.draft, "From A", "the text is back")
        XCTAssertEqual(center.drafts.draft(0).attachments.map(\.name), ["notes.md"], "its file with it")
        XCTAssertEqual(center.drafts.draft(0).notice, "No room on the Mac.", "the reason waits on the New chat screen")
    }

    /// Two lost `chat_new` answers: `ChatUI` waits for the hub to come back before it gives up, and the New chat's
    /// send is unfinished all that while (review round 4, N4) — New chat shows that chat, a rebuilt screen holds Send,
    /// and over another chat New chat is off; once it gives up, New chat is back.
    func testANewChatWaitingToReconnectIsStillTheOneNewChat() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let navigation = navigation(center)
        let (composer, send) = try await newChatWaiting(center, navigation, withFile: false)
        composer.conversation.start()
        defer { composer.conversation.stop() }
        try await pollBounded({ self.sleeper.requested.filter { $0 == ChatSendCoordinator.echoPatience }.count == 1 }, "patience")
        sleeper.tick()
        try await pollBounded({ self.sleeper.requested.filter { $0 == ChatSendCoordinator.echoPatience }.count == 2 }, "resent")
        sleeper.tick()
        try await pollBounded({ self.sleeper.requested.contains(ChatConversationModel.reconnectPatience) }, "waits to reconnect")
        XCTAssertFalse(center.sending.isCreatingNewChat, "no chat_new waits now")
        XCTAssertNil(center.sending.pending[0])
        XCTAssertTrue(center.isNewChatUnfinished)
        let key = navigation.chatScreenKey(.new)
        ChatsTabView.openNewChat(navigation, center: center)
        XCTAssertEqual(navigation.chatScreenKey(.new), key, "New chat shows the waiting chat")
        XCTAssertEqual(
            center.hold(.new, nil, composerSending: false, host: .mac), ChatText.waitingForHub(.mac), "a rebuilt screen holds Send"
        )
        navigation.open(ChatRoute(id: 7), in: .chats)
        ChatsTabView.openNewChat(navigation, center: center)
        XCTAssertEqual(navigation.chatsPath, [ChatRoute.new], "over another chat it goes back to the waiting one")
        XCTAssertEqual(navigation.chatScreenKey(.new), key, "under its own generation")

        sleeper.tick()
        let applied = await send.value
        XCTAssertFalse(applied, "given up")
        XCTAssertFalse(center.isNewChatUnfinished)
        ChatsTabView.openNewChat(navigation, center: center)
        XCTAssertNotEqual(navigation.chatScreenKey(.new), key, "given up: New chat opens a fresh one")
        XCTAssertNil(center.hold(.new, nil, composerSending: false, host: .mac))
    }

    /// A late `chat_new` reply of a hub switched away from (review round 4, codex): the shown hub's New chat keeps
    /// its route, and the saved chat is the old hub's alone.
    func testALateNewChatOfAnotherHubLeavesTheShownRoute() async throws {
        final class Shown { var center: ChatsCenter?; init(_ center: ChatsCenter) { self.center = center } }
        let centerA = ChatFixture.center(recorder, sleeper: sleeper)
        let centerB = ChatFixture.center(RecordingChatSender(), sleeper: sleeper)
        let shown = Shown(centerA)
        let isActive: @MainActor (ChatsCenter) -> Bool = { [shown] in shown.center === $0 }
        let navigation = AppNavigation()
        ChatsTabView.adoptNewChats(of: centerA, into: navigation, isActive: isActive)
        let (composerA, send) = try await newChatWaiting(centerA, navigation, withFile: false)

        shown.center = centerB
        navigation.resetStacks()
        ChatsTabView.adoptNewChats(of: centerB, into: navigation, isActive: isActive)
        ChatsTabView.openNewChat(navigation, center: centerB)
        let key = navigation.chatScreenKey(.new)
        let (_, composerB) = screen(centerB, .new)

        centerA.receiveApplied(applied(1, kind: .chatNew, result: ["conversation_id": .integer(88)]))
        try await pollBounded({ composerA.conversation.conversationID == 88 }, "A's screen follows its chat")
        XCTAssertEqual(navigation.chatsPath, [ChatRoute.new], "B's New chat stays new")
        XCTAssertEqual(navigation.chatScreenKey(.new), key)
        XCTAssertNil(composerB.conversation.conversationID)
        XCTAssertEqual(centerA.drafts.draft(88).text, "From A")
        XCTAssertEqual(centerB.drafts.draft(88).text, "", "nothing of A's on B")
        try await pollBounded({ (try? self.recorder.params(ChatTurnParams.self).count) == 1 }, "A's turn sent")
        try applyTurn(centerA)
        await send.value
    }

    /// A New chat's send applied after its screen was left for another chat and the saved chat reopened from its
    /// row (review round 4, N3): the text sent leaves the reopened field once, the text typed after it stays.
    func testANewChatSentAndLeftIsTakenOutOfTheReopenedChat() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let navigation = navigation(center)
        let (composer, send) = try await newChatWaiting(center, navigation, withFile: false)
        center.composerAppeared(composer)
        center.register(composer, for: 0)
        navigation.open(ChatRoute(id: 7), in: .chats)
        center.composerDisappeared(composer)
        composer.leave()
        center.keepDraft(0, text: composer.draft, quotes: composer.quotes)

        center.receiveApplied(applied(1, kind: .chatNew, result: ["conversation_id": .integer(88)]))
        XCTAssertEqual(navigation.chatsPath, [ChatRoute(id: 7)])
        try await pollBounded({ (try? self.recorder.params(ChatTurnParams.self).count) == 1 }, "turn sent")
        navigation.open(ChatRoute(id: 88), in: .chats)
        let (_, reopened) = screen(center, ChatRoute(id: 88))
        center.composerAppeared(reopened)
        center.register(reopened, for: 88)
        XCTAssertEqual(reopened.draft, "From A", "kept until applied (CHAT-01)")
        reopened.draft = "From A\nand more"
        center.keepDraft(88, text: reopened.draft, quotes: reopened.quotes)

        try applyTurn(center)
        await send.value
        XCTAssertEqual(reopened.draft, "and more", "the sent text left the reopened field")
    }

    /// The waiting `chat_new` saved: the route names the chat, and New chat then opens a fresh, empty composer.
    func testASavedNewChatIsAdoptedAndTheNextNewChatIsEmpty() async throws {
        var uploaded: [ChatAttachmentUploadPayload] = []
        let center = ChatFixture.center(recorder, sleeper: sleeper, uploads: ChatUploads { payload, _ in uploaded.append(payload) })
        let navigation = navigation(center)
        let (_, send) = try await newChatWaiting(center, navigation)
        let key = navigation.chatScreenKey(.new)
        center.receiveApplied(applied(1, kind: .chatNew, result: ["conversation_id": .integer(88)]))
        try await poll({ navigation.chatsPath == [ChatRoute(id: 88)] }, "the route adopted")
        XCTAssertEqual(navigation.chatScreenKey(ChatRoute(id: 88)), key, "the live screen stays")
        XCTAssertFalse(center.sending.isCreatingNewChat)
        ChatsTabView.openNewChat(navigation, center: center)
        XCTAssertEqual(navigation.chatsPath, [ChatRoute.new])
        XCTAssertNotEqual(navigation.chatScreenKey(.new), key, "a fresh screen")
        let (_, next) = center.conversation(.new)
        XCTAssertEqual(next.draft, "", "an empty composer")
        XCTAssertTrue(center.drafts.draft(0).attachments.isEmpty, "the file went with its chat")
        try await poll({ uploaded.count == 1 }, "upload sent")
        var echo = try XCTUnwrap(uploaded.first)
        echo.status = .applied
        echo.attachmentID = 501
        center.sending.receiveUpload(echo)
        try await poll({ (try? self.recorder.params(ChatTurnParams.self).count) == 1 }, "turn sent")
        try applyTurn(center)
        await send.value
    }

    /// A New chat screen built while the first send waits (a fold rebuilds it over the sent text) holds Send: a
    /// second tap cannot start a second `chat_new` (review round 3, item 5).
    func testARebuiltNewChatScreenHoldsSendWhileTheFirstWaits() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let navigation = navigation(center)
        let (_, send) = try await newChatWaiting(center, navigation, withFile: false)
        XCTAssertEqual(
            center.hold(.new, nil, composerSending: false, host: .mac), ChatText.waitingForHub(.mac),
            "the rebuilt composer is not sending, the new chat's send is"
        )
        XCTAssertNil(center.hold(.new, nil, composerSending: true, host: .mac), "the sending composer keeps its own state")
        center.receiveApplied(applied(1, kind: .chatNew, result: ["conversation_id": .integer(88)]))
        try await poll({ (try? self.recorder.params(ChatTurnParams.self).count) == 1 }, "turn sent")
        try applyTurn(center)
        await send.value
        XCTAssertNil(center.hold(.new, nil, composerSending: false, host: .mac), "nothing waits: Send is free")
    }

    /// The composer's skill and mentions and the send's client key travel on `chat_turn` (the relay contract).
    func testTheTurnCarriesComposeAndClientKey() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let (_, composer) = screen(center, ChatRoute(id: 7))
        composer.draft = "Status for @Alice"
        composer.skill = "weekly-report"
        composer.mentions = [ChatCompose.Mention(kind: "person", id: "U1", label: "Alice")]
        _ = Task { await composer.send() }
        try await poll({ (try? self.recorder.params(ChatTurnParams.self).count) == 1 }, "turn sent")
        let sent = try XCTUnwrap(try recorder.params(ChatTurnParams.self).first)
        XCTAssertEqual(sent.compose, ChatCompose(skill: "weekly-report", mentions: [.init(kind: "person", id: "U1", label: "Alice")]))
        XCTAssertEqual(sent.clientKey?.isEmpty, false)
        XCTAssertEqual(try copy(center).outgoing().sends.first?.clientKey, sent.clientKey)
    }

    private func copy(_ center: ChatsCenter) -> ChatOfflineCopy { center.copy }

    /// A draft whose field showed a chip sends and keeps the expanded text, never the label (#2833 §4.2): the field
    /// writes the payload into the composer's draft, and the turn and the outgoing copy carry that.
    func testOutgoingDraftHoldsExpandedText() async throws {
        let log = (1...20).map { "acme worker: step \($0) done" }.joined(separator: "\n")
        var field = ComposerFieldState(bound: "")
        _ = field.edited(display: "see ")
        guard case .chip(let label) = field.paste(text: log, inlinePastes: false) else {
            return XCTFail("a long paste is a chip")
        }
        let expanded = field.edited(display: "see " + label)
        XCTAssertEqual(expanded, "see " + log)

        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let (_, composer) = screen(center, ChatRoute(id: 7))
        composer.draft = expanded
        _ = Task { await composer.send() }
        try await poll({ (try? self.recorder.params(ChatTurnParams.self).count) == 1 }, "turn sent")
        XCTAssertEqual(center.sending.pending[7]?.text, "see " + log)
        let kept = try XCTUnwrap(try copy(center).outgoing().sends.first)
        XCTAssertEqual(kept.text, "see " + log)
        XCTAssertFalse(kept.draftText.contains("[Pasted text #"), "the label never reaches the kept draft")
    }

    /// A saved chat sends its staged files with no text (uploads, then the turn); a new chat with files only cannot send.
    func testFilesOnlySendOnASavedChatButNotANewOne() async throws {
        var uploaded: [ChatAttachmentUploadPayload] = []
        let center = ChatFixture.center(recorder, sleeper: sleeper, uploads: ChatUploads { payload, _ in uploaded.append(payload) })
        let (_, fresh) = screen(center, .new)
        XCTAssertNil(center.attach(data: Data("notes".utf8), fileName: "notes.md", conversation: 0))
        fresh.hasShellAttachments = !center.drafts.draft(0).attachments.isEmpty
        XCTAssertFalse(fresh.canSend, "a new chat needs text")

        let (_, composer) = screen(center, ChatRoute(id: 7))
        XCTAssertNil(center.attach(data: Data("notes".utf8), fileName: "notes.md", conversation: 7))
        composer.hasShellAttachments = !center.drafts.draft(7).attachments.isEmpty
        XCTAssertTrue(composer.canSend)
        let send = Task { await composer.send() }
        try await poll({ uploaded.count == 1 }, "upload sent")
        var echo = try XCTUnwrap(uploaded.first)
        echo.status = .applied
        echo.attachmentID = 77
        center.sending.receiveUpload(echo)
        try await poll({ (try? self.recorder.params(ChatTurnParams.self).count) == 1 }, "turn sent")
        let turn = try XCTUnwrap(try recorder.params(ChatTurnParams.self).first)
        XCTAssertEqual(turn.conversationID, 7)
        XCTAssertEqual(turn.text, "")
        XCTAssertEqual(turn.attachmentIDs, [77])
        center.receiveApplied(applied(1, kind: .chatTurn, result: ["user_message_id": .integer(5)]))
        await send.value
        XCTAssertTrue(center.drafts.draft(7).attachments.isEmpty, "sent: the pills go")
    }

    /// Sent while an answer runs, a message takes the staged files with it into the queue (the pills clear); when it
    /// goes it uploads only those, and files staged after it stay staged for the next message.
    func testAQueuedMessageCarriesOnlyTheFilesStagedWhenItWasQueued() async throws {
        var uploaded: [ChatAttachmentUploadPayload] = []
        let center = ChatFixture.center(recorder, sleeper: sleeper, uploads: ChatUploads { payload, _ in uploaded.append(payload) })
        let (conversation, composer) = screen(center, ChatRoute(id: 7))
        let pending = ChatFeed.Message(id: 4, role: "assistant", text: "", status: "partial", createdAt: ChatFixture.now)
        conversation.store.apply(.snapshot(ChatFeed(
            conversation: ChatFeed.Conversation(id: 7, title: "Plan", lease: ChatFeed.Lease(owner: "desktop", turnID: "t4")),
            messages: [pending]
        )))
        XCTAssertNil(center.attach(data: Data("notes".utf8), fileName: "notes.md", conversation: 7))
        composer.hasShellAttachments = !center.drafts.draft(7).attachments.isEmpty
        composer.draft = "With notes"
        await composer.send()
        XCTAssertEqual(composer.queued.count, 1)
        XCTAssertTrue(center.drafts.draft(7).attachments.isEmpty, "the pills went with the queued message")
        XCTAssertNil(center.attach(data: Data("later".utf8), fileName: "later.md", conversation: 7))
        XCTAssertEqual(center.drafts.draft(7).attachments.map(\.name), ["later.md"])

        let done = ChatFeed.Message(id: 4, role: "assistant", text: "Done.", status: "complete", createdAt: ChatFixture.now)
        conversation.store.apply(.snapshot(ChatFeed(conversation: ChatFeed.Conversation(id: 7, title: "Plan"), messages: [done])))
        try await poll({ uploaded.count == 1 }, "the queued message's file uploads")
        var echo = try XCTUnwrap(uploaded.first)
        XCTAssertEqual(echo.name, "notes.md")
        echo.status = .applied
        echo.attachmentID = 77
        center.sending.receiveUpload(echo)
        try await poll({ (try? self.recorder.params(ChatTurnParams.self).count) == 1 }, "turn sent")
        let turn = try XCTUnwrap(try recorder.params(ChatTurnParams.self).first)
        XCTAssertEqual(turn.text, "With notes")
        XCTAssertEqual(turn.attachmentIDs, [77])
        center.receiveApplied(applied(1, kind: .chatTurn, result: ["user_message_id": .integer(5)]))
        try await poll({ composer.queued.isEmpty }, "applied")
        XCTAssertEqual(center.drafts.draft(7).attachments.map(\.name), ["later.md"], "the later file stays staged")
        XCTAssertEqual(uploaded.count, 1)
    }

    /// A files-only message queued while an answer runs, then removed: its files are discarded, and the pills stay
    /// empty (no empty row is left behind).
    func testAFilesOnlyQueuedMessageCarriesItsFilesAndRemovingItDropsThem() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let (conversation, composer) = screen(center, ChatRoute(id: 7))
        let pending = ChatFeed.Message(id: 4, role: "assistant", text: "", status: "partial", createdAt: ChatFixture.now)
        conversation.store.apply(.snapshot(ChatFeed(
            conversation: ChatFeed.Conversation(id: 7, title: "Plan", lease: ChatFeed.Lease(owner: "desktop", turnID: "t4")),
            messages: [pending]
        )))
        XCTAssertNil(center.attach(data: Data("notes".utf8), fileName: "notes.md", conversation: 7))
        composer.hasShellAttachments = !center.drafts.draft(7).attachments.isEmpty
        await composer.send()
        composer.hasShellAttachments = !center.drafts.draft(7).attachments.isEmpty
        XCTAssertEqual(composer.queued.map(\.preview), ["notes.md"])
        XCTAssertFalse(composer.canSend, "nothing left to queue twice")
        composer.removeQueued(composer.queued[0].id)
        XCTAssertTrue(center.drafts.draft(7).attachments.isEmpty)
        XCTAssertTrue(center.drafts.frozen.isEmpty)
    }

    /// A question card's answer (`sendFixed`) is its own message: it neither uploads the staged files nor clears them;
    /// the composer's next send still takes them.
    func testACardAnswerLeavesTheStagedFilesInTheDraft() async throws {
        var uploaded: [ChatAttachmentUploadPayload] = []
        let center = ChatFixture.center(recorder, sleeper: sleeper, uploads: ChatUploads { payload, _ in uploaded.append(payload) })
        let (_, composer) = screen(center, ChatRoute(id: 7))
        XCTAssertNil(center.attach(data: Data("notes".utf8), fileName: "notes.md", conversation: 7))
        let staged = try XCTUnwrap(center.drafts.draft(7).attachments.first)

        let answer = Task { await composer.sendFixed("Option B") }
        try await poll({ (try? self.recorder.params(ChatTurnParams.self).count) == 1 }, "answer sent")
        let fixed = try XCTUnwrap(try recorder.params(ChatTurnParams.self).first)
        XCTAssertEqual(fixed.text, "Option B")
        XCTAssertEqual(fixed.attachmentIDs, [], "the answer carries no staged file")
        XCTAssertTrue(uploaded.isEmpty, "nothing uploaded for the answer")
        center.receiveApplied(applied(1, kind: .chatTurn, result: ["user_message_id": .integer(5)]))
        await answer.value
        XCTAssertEqual(center.drafts.draft(7).attachments.map(\.id), [staged.id], "the pill stays staged")

        composer.draft = "Read this"
        let send = Task { await composer.send() }
        try await poll({ uploaded.count == 1 }, "upload sent")
        var echo = try XCTUnwrap(uploaded.first)
        echo.status = .applied
        echo.attachmentID = 77
        center.sending.receiveUpload(echo)
        try await poll({ (try? self.recorder.params(ChatTurnParams.self).count) == 2 }, "composer turn sent")
        XCTAssertEqual(try recorder.params(ChatTurnParams.self).last?.attachmentIDs, [77], "the composer's send takes them")
        center.receiveApplied(applied(2, kind: .chatTurn, result: ["user_message_id": .integer(6)]))
        await send.value
        XCTAssertTrue(center.drafts.draft(7).attachments.isEmpty, "sent: the pills go")
    }

    func testARefusedUploadBringsTheDraftBackWithRetry() async throws {
        var uploaded: [ChatAttachmentUploadPayload] = []
        let center = ChatFixture.center(recorder, sleeper: sleeper, uploads: ChatUploads { payload, _ in uploaded.append(payload) })
        let (_, composer) = screen(center, ChatRoute(id: 7))
        XCTAssertNil(center.attach(data: Data("notes".utf8), fileName: "notes.md", conversation: 7))
        composer.draft = "Read this"
        let send = Task { await composer.send() }
        try await poll({ uploaded.count == 1 }, "upload sent")
        var echo = try XCTUnwrap(uploaded.first)
        echo.status = .failed
        echo.errorMessage = "notes.md is larger than 262 KB"
        center.sending.receiveUpload(echo)
        await send.value
        XCTAssertEqual(composer.draft, "Read this", "draft back")
        XCTAssertEqual(composer.line, "notes.md is larger than 262 KB")
        let file = try XCTUnwrap(center.drafts.draft(7).attachments.first)
        XCTAssertEqual(file.state, .failed("notes.md is larger than 262 KB"))
        center.retryAttachment(file.id, conversation: 7)
        XCTAssertNotEqual(center.drafts.draft(7).attachments.first?.id, file.id, "a retry after a refusal is a fresh upload id")
        XCTAssertTrue(try recorder.params(ChatTurnParams.self).isEmpty)
    }

    func testOfflineNothingIsSent() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let (conversation, composer) = screen(center, ChatRoute(id: 7), gate: ChatsGateModel(ChatFixture.inputs(mac: .offline)))
        conversation.start()
        defer { conversation.stop() }
        try await poll({ conversation.reachability != .connected }, "the gate's state reached the screen")
        composer.draft = "Hello"
        XCTAssertFalse(composer.canSend)
        await composer.send()
        XCTAssertTrue(recorder.sent.isEmpty, "D3: nothing is queued while the hub is away")
        XCTAssertEqual(composer.draft, "Hello", "the draft stays")
        XCTAssertEqual(composer.stateLine?.text, ChatText.offline(.mac))
    }
}

/// Approvals (spec §4.5, mockup 2c): Approve and Reject send `chat_action_answer` with the hash shown, once; without the
/// `permissions` grant the card has no buttons and points to the hub; a stale hash comes back as "The action changed —
/// look again".
@MainActor
final class ChatApprovalWiringTests: XCTestCase {
    private var sleeper: TickSleeper!
    private var recorder: RecordingChatSender!
    private var center: ChatsCenter!
    private let action = ChatFeed.Action(
        id: 31, tool: "send_slack_message", title: "Send Slack message", argsDisplay: "#release · acme", argsSHA256: "abc123", status: "pending"
    )

    override func setUp() async throws {
        sleeper = TickSleeper()
        recorder = RecordingChatSender()
        center = ChatFixture.center(recorder, sleeper: sleeper)
        var snapshot = center.snapshot
        snapshot.feeds[7] = ChatFixture.entry(ChatFixture.feed(messages: [ChatFixture.message(1, "user")], actions: [action]))
        center.apply(snapshot)
        center.setGate(ChatsGateModel(ChatFixture.inputs()))
    }

    override func tearDown() async throws {
        sleeper.cancelAll()
    }

    private func card(_ action: ChatFeed.Action? = nil, permissions: Bool = true) -> ChatApprovalCardModel {
        center.client.approvalCard(ChatApprovalPayload(action: action ?? self.action), permissions: permissions, host: .mac)
    }

    func testApproveSendsTheShownHash() async throws {
        let card = card()
        XCTAssertTrue(card.canAnswer)
        XCTAssertEqual(card.toneUse.tone, PhoneTone.waitingForYou)
        let answer = Task { await center.client.decide(card.payload, .approve, permissions: true) }
        try await poll({ (try? self.recorder.params(ChatActionAnswerParams.self).count) == 1 }, "answer")
        let expected = ChatActionAnswerParams(actionID: 31, decision: .approve, argsSHA256: "abc123")
        XCTAssertEqual(try recorder.params(ChatActionAnswerParams.self), [expected])
        XCTAssertEqual(self.card().line, ChatApprovalCardModel.sendingLine, "in flight")
        XCTAssertFalse(self.card().canAnswer)
        XCTAssertFalse(self.card().state.canAnswer, "the shared card's buttons are off")
        await center.client.decide(card.payload, .approve, permissions: true)
        XCTAssertEqual(try recorder.params(ChatActionAnswerParams.self).count, 1, "a second tap sends nothing")
        var echo = ActionRequestPayload(id: RecordingChatSender.actionID(1), kind: .chatActionAnswer, entityID: nil, createdAt: ChatFixture.now)
        echo.status = .applied
        center.receiveApplied(echo)
        await answer.value
        XCTAssertNil(self.card().line)
    }

    func testWithoutPermissionsTheCardPointsToTheHub() async throws {
        let card = card(permissions: false)
        XCTAssertFalse(card.showsButtons)
        XCTAssertFalse(card.state.showsButtons, "the shared card draws no Approve or Reject")
        XCTAssertEqual(card.line, "Approve on the Mac")
        XCTAssertEqual(card.state.line, "Approve on the Mac")
        await center.client.decide(card.payload, .approve, permissions: false)
        XCTAssertTrue(recorder.sent.isEmpty)
    }

    func testAStaleHashSaysTheActionChanged() async throws {
        let answer = Task { await center.client.decide(ChatApprovalPayload(action: action), .reject, permissions: true) }
        try await poll({ (try? self.recorder.params(ChatActionAnswerParams.self).count) == 1 }, "queued")
        var snapshot = center.snapshot
        snapshot.failures = [RecordingChatSender.actionID(1): ChatActionFailure(reason: .changed, message: "changed")]
        center.apply(snapshot)
        await answer.value
        XCTAssertEqual(card().line, "The action changed — look again")
        XCTAssertEqual(card().canAnswer, true, "look again, then answer again")
    }

    func testASettledActionShowsItsOutcomeInGrey() throws {
        let done = ChatFeed.Action(
            id: 31, tool: "send_slack_message", title: "Send Slack message", argsDisplay: "", argsSHA256: "abc123", status: "applied"
        )
        let card = card(done)
        XCTAssertEqual(card.line, "Done")
        XCTAssertFalse(card.showsButtons)
        XCTAssertFalse(card.toneUse.isWaitingOrAsk)
    }
}

/// The kept draft of a main-chat conversation around a relay send (CHAT-01): the coordinator settles it only for a
/// screen that is closed (its composer cannot), with the sent quotes; a live composer settles its own field; a
/// refusal or a fixed answer leaves it.
@MainActor
final class ChatKeptDraftTests: XCTestCase {
    private var sleeper: TickSleeper!
    private var recorder: RecordingChatSender!

    override func setUp() async throws {
        sleeper = TickSleeper()
        recorder = RecordingChatSender()
    }

    override func tearDown() async throws {
        sleeper.cancelAll()
    }

    private func applied(_ index: Int) -> ActionRequestPayload {
        var echo = ActionRequestPayload(id: RecordingChatSender.actionID(index), kind: .chatTurn, entityID: nil, createdAt: ChatFixture.now)
        echo.status = .applied
        echo.result = ["user_message_id": .integer(40), "assistant_message_id": .integer(41), "turn_id": .string("t")]
        return echo
    }

    /// A screen on chat 7 with its composer on screen, as the view registers it.
    private func screen(_ center: ChatsCenter) -> ChatComposerModel {
        center.setGate(ChatsGateModel(ChatFixture.inputs()))
        let (_, composer) = center.conversation(ChatRoute(id: 7))
        center.composerAppeared(composer)
        return composer
    }

    /// The view's draft wiring.
    private func type(_ center: ChatsCenter, _ composer: ChatComposerModel, _ text: String) {
        composer.draft = text
        center.keepDraft(7, text: composer.draft, quotes: composer.quotes)
    }

    private func send(_ composer: ChatComposerModel) async throws -> Task<Bool, Never> {
        let send = Task { await composer.send() }
        try await pollBounded({ (try? self.recorder.params(ChatTurnParams.self).count) == 1 }, "turn sent")
        return send
    }

    private func finish(_ task: Task<Bool, Never>) async throws {
        var done = false
        Task { _ = await task.value; done = true }
        try await pollBounded({ done }, "the send finished")
    }

    func testAClosedScreensKeptDraftIsSettledWithItsQuotes() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let composer = screen(center)
        composer.addQuote("the SSO deadline")
        type(center, composer, "When?")
        let send = try await send(composer)
        center.composerDisappeared(composer)
        center.receiveApplied(applied(1))
        try await finish(send)
        XCTAssertEqual(center.drafts.draft(7).text, "")
        XCTAssertEqual(center.drafts.draft(7).quotes, [], "the sent quotes leave with the text")
    }

    func testTextTypedAfterASendSurvivesAClosedScreen() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let composer = screen(center)
        type(center, composer, "Hi")
        let send = try await send(composer)
        type(center, composer, "Hi and more")
        center.composerDisappeared(composer)
        center.receiveApplied(applied(1))
        try await finish(send)
        XCTAssertEqual(center.drafts.draft(7).text, "and more")
    }

    /// The screen is left (`composerDisappeared`, then `leave()`) while its Send waits for the echo, and the kept draft
    /// starts with the sent text again: the applied send leaves it once (the coordinator settles it; the composer's
    /// `onLateApplied` only drops the key), so "Hi Hi again" keeps "Hi again".
    func testASendAppliedAfterLeavingIsTakenOutOfTheKeptDraftOnce() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let composer = screen(center)
        center.register(composer, for: 7)
        type(center, composer, "Hi")
        let send = try await send(composer)
        type(center, composer, "Hi Hi again")
        center.composerDisappeared(composer)
        composer.leave()
        center.keepDraft(7, text: composer.draft, quotes: composer.quotes, clientKey: composer.keptDraft.clientKey)
        center.receiveApplied(applied(1))
        try await finish(send)
        XCTAssertEqual(center.drafts.draft(7).text, "Hi again", "the sent text leaves the kept draft exactly once")
        let (_, reopened) = center.conversation(ChatRoute(id: 7))
        XCTAssertEqual(reopened.draft, "Hi again")
    }

    /// Left with the field still exactly the message on its way: the kept draft holds its key; once applied the text
    /// and the key both go, so a later Send of the same words is a new turn.
    func testASendAppliedAfterLeavingDropsItsKeyFromTheKeptDraft() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let composer = screen(center)
        center.register(composer, for: 7)
        type(center, composer, "Hi")
        let send = try await send(composer)
        center.composerDisappeared(composer)
        composer.leave()
        center.keepDraft(7, text: composer.draft, quotes: composer.quotes, clientKey: composer.keptDraft.clientKey)
        XCTAssertNotNil(center.drafts.draft(7).clientKey, "the kept draft is the send on its way")
        center.receiveApplied(applied(1))
        try await finish(send)
        XCTAssertEqual(center.drafts.draft(7).text, "")
        XCTAssertNil(center.drafts.draft(7).clientKey)
    }

    func testARefusedSendLeavesTheKeptDraft() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let composer = screen(center)
        type(center, composer, "Hi")
        let send = try await send(composer)
        center.composerDisappeared(composer)
        var snapshot = center.snapshot
        snapshot.failures = [RecordingChatSender.actionID(1): ChatActionFailure(reason: .conversationBusy, message: "busy")]
        center.apply(snapshot)
        try await finish(send)
        XCTAssertEqual(center.drafts.draft(7).text, "Hi", "a refused send is never settled away")
    }

    func testAFixedAnswerLeavesAnUnrelatedDraft() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let composer = screen(center)
        type(center, composer, "Yes, and also the budget")
        let answer = Task { await composer.sendFixed("Yes"); return true }
        try await pollBounded({ (try? self.recorder.params(ChatTurnParams.self).count) == 1 }, "answered")
        center.composerDisappeared(composer)
        center.receiveApplied(applied(1))
        try await finish(answer)
        XCTAssertEqual(center.drafts.draft(7).text, "Yes, and also the budget")
    }

    func testTypingDuringAnInFlightSendKeepsAllOfIt() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let composer = screen(center)
        type(center, composer, "Hi")
        let send = try await send(composer)
        type(center, composer, "Hi Hi again")
        center.receiveApplied(applied(1))
        try await finish(send)
        XCTAssertEqual(composer.draft, "Hi again", "the live composer settles its own field")
        XCTAssertEqual(center.drafts.draft(7).text, "Hi Hi again", "the coordinator leaves a live composer's draft to it")
    }

    func testAnotherScreensCardAnswerDoesNotKeepASentDraft() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let first = screen(center)
        type(center, first, "Hi")
        let send = try await send(first)
        center.composerDisappeared(first)
        // Reopened: a card answer of the new screen is on its way when the first send is applied.
        let (_, second) = center.conversation(ChatRoute(id: 7))
        center.composerAppeared(second)
        let answer = Task { await second.sendFixed("Yes"); return true }
        try await pollBounded({ (try? self.recorder.params(ChatTurnParams.self).count) == 2 }, "answer sent")
        center.receiveApplied(applied(1))
        try await finish(send)
        XCTAssertEqual(center.drafts.draft(7).text, "", "the sent text is settled: its own composer is gone")
        center.receiveApplied(applied(2))
        try await finish(answer)
    }

    func testOnlyTheSentQuoteLeaves() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let composer = screen(center)
        composer.addQuote("the SSO deadline")
        type(center, composer, "When?")
        let send = try await send(composer)
        composer.addQuote("the SSO deadline")
        center.keepDraft(7, text: composer.draft, quotes: composer.quotes)
        center.composerDisappeared(composer)
        center.receiveApplied(applied(1))
        try await finish(send)
        XCTAssertEqual(center.drafts.draft(7).quotes.map(\.quote), ["the SSO deadline"], "a second quote of the passage, not sent, stays")
    }

    /// A queued message's turn never settles the kept draft, even with no composer on screen: its text left the field
    /// when it was queued, so the kept draft holds only what was typed or returned since.
    func testAQueuedTurnLeavesTheKeptDraft() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        center.keepDraft(7, text: "Hi and more", quotes: [])
        let request = ChatSendCoordinator.Request(conversationID: 7, text: "Hi", draft: ChatDraft(text: "Hi"),
                                                  restoresDraft: false, queued: true)
        let send = Task { _ = await center.sending.sendTurn(request); return true }
        try await pollBounded({ (try? self.recorder.params(ChatTurnParams.self).count) == 1 }, "turn sent")
        center.receiveApplied(applied(1))
        try await finish(send)
        XCTAssertEqual(center.drafts.draft(7).text, "Hi and more")
    }

    /// The conversation screen registers its composer while on screen (the kept draft's owner).
    func testTheConversationScreenRegistersItsComposer() throws {
        let file = URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent() // Tests
            .deletingLastPathComponent() // WatchtowerMobile
            .appendingPathComponent("Sources/Features/Chats/ChatConversationView.swift")
        let source = try String(contentsOf: file, encoding: .utf8)
        let appear = try XCTUnwrap(source.range(of: ".onAppear {"))
        let disappear = try XCTUnwrap(source.range(of: ".onDisappear {"))
        let appearBody = source[appear.upperBound...].prefix(200)
        let disappearBody = source[disappear.upperBound...].prefix(200)
        XCTAssertTrue(appearBody.contains("center.composerAppeared(composer)"))
        XCTAssertTrue(disappearBody.contains("center.composerDisappeared(composer)"))
    }
}

/// The provisional bubble's stage on the phone (spec 2026-12-13-phone-live-feedback §5): "Tower picked it up" once
/// the hub's `received` echo is on the queued turn of this send's client key.
@MainActor
final class ChatsCenterTests: XCTestCase {
    private func queued(_ key: String, echo: ActionStatus?) throws -> QueuedChatAction {
        QueuedChatAction(kind: .chatTurn,
                         params: try ChatTurnParams(conversationID: 7, mode: .send, text: "Hi", clientKey: key).wireParams(),
                         echoStatus: echo)
    }

    func testStageReceivedFromEcho() throws {
        let center = ChatFixture.center(RecordingChatSender(), sleeper: TickSleeper())
        center.apply(ChatsSnapshot(queued: ["a1": try queued("k", echo: nil)]))
        XCTAssertEqual(center.client.sendStage(clientKey: "k"), .sending, "queued, the hub has not said it has it")
        center.apply(ChatsSnapshot(queued: ["a1": try queued("k", echo: .received)]))
        XCTAssertEqual(center.client.sendStage(clientKey: "k"), .received)
        XCTAssertEqual(center.client.sendStage(clientKey: "other"), .sending, "another send's echo is not this one's")
    }
}
