import ChatUI
import ChatWire
import GRDB
import WatchtowerChatText
import WatchtowerKit
import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// CHAT-01 across a kill (fix round 1): a send is kept in the hub's copy until its `chat_turn` is applied; a
/// relaunch gives back a send that never reached its turn or that the hub refused, and a lost echo gives the text
/// back after the patience.
@MainActor
final class ChatSendRecoveryTests: XCTestCase {
    private var sleeper: TickSleeper!
    private var recorder: RecordingChatSender!
    private var copy: ChatOfflineCopy!

    override func setUp() async throws {
        sleeper = TickSleeper()
        recorder = RecordingChatSender()
        copy = try ChatOfflineCopy(path: nil)
    }

    override func tearDown() async throws {
        sleeper.cancelAll()
    }

    private var withdrawals: [String] = []
    /// What the outbox says when a send gives up: taken back, or the hub may have it.
    private var withdrawal = OutboxWithdrawal.withdrawn

    private func center(uploads: ChatUploads = .none) -> ChatsCenter {
        let sleeper: TickSleeper = sleeper
        return ChatsCenter(
            sender: recorder.sender, uploads: uploads, copy: copy,
            withdraw: { [weak self] id in
                self?.withdrawals.append(id)
                return self?.withdrawal ?? .onItsWay
            },
            now: { ChatFixture.now }, sleep: { try await sleeper.sleep($0) }
        )
    }

    private func queuedTurn(_ id: String, conversation: Int64, text: String) throws -> [String: QueuedChatAction] {
        [id: QueuedChatAction(kind: .chatTurn, params: try ChatTurnParams(conversationID: conversation, mode: .send, text: text).wireParams())]
    }

    private func applied(_ index: Int, _ kind: ActionKind, _ result: [String: JSONValue]) -> ActionRequestPayload {
        var echo = ActionRequestPayload(id: RecordingChatSender.actionID(index), kind: kind, entityID: nil, createdAt: ChatFixture.now)
        echo.status = .applied
        echo.result = result
        return echo
    }

    /// A conversation screen's composer over the center's client, the hub answering, with `text` (and `quote`) typed.
    private func composer(_ center: ChatsCenter, _ route: ChatRoute, text: String, quote: String? = nil) -> ChatComposerModel {
        center.setGate(ChatsGateModel(ChatFixture.inputs()))
        let (_, composer) = center.conversation(route)
        if let quote { composer.addQuote(quote) }
        composer.draft = text
        return composer
    }

    func testARelaunchBetweenChatNewAndChatTurnGivesTheDraftBack() async throws {
        let first = center(uploads: ChatUploads { _, _ in })
        first.setGate(ChatsGateModel(ChatFixture.inputs()))
        let (conversation, composer) = first.conversation(.new)
        XCTAssertNil(first.attach(data: Data("notes".utf8), fileName: "notes.md", conversation: 0))
        composer.draft = "Read this"
        _ = Task { await composer.send() }
        try await poll({ !((try? self.recorder.params(ChatNewParams.self)) ?? []).isEmpty }, "chat_new")
        XCTAssertEqual(try copy.outgoing().sends.first?.text, "Read this", "kept before chat_new goes")
        first.receiveApplied(applied(1, .chatNew, ["conversation_id": .integer(88)]))
        try await poll({ conversation.conversationID == 88 }, "created")
        XCTAssertEqual(try copy.outgoing().sends.first?.conversationID, 88, "the send is kept with its new chat")

        // The app is killed during the upload; the next launch reads the kept send.
        let second = center()
        second.apply(ChatsSnapshot())
        XCTAssertEqual(second.drafts.draft(88).text, "Read this")
        XCTAssertEqual(second.drafts.draft(88).notice, ChatSendCoordinator.couldNotSend)
        XCTAssertEqual(second.drafts.draft(88).attachments.map(\.name), ["notes.md"])
        XCTAssertTrue(try copy.outgoing().sends.isEmpty)
        // The conversation screen opens on it, the file among its pills.
        let (_, reopened) = second.conversation(ChatRoute(id: 88))
        XCTAssertEqual(reopened.draft, "Read this")
    }

    func testARefusalAfterARelaunchGivesTheTextBackWithTheReason() async throws {
        let first = center()
        let composer = composer(first, ChatRoute(id: 7), text: "When?", quote: "the SSO deadline")
        _ = Task { await composer.send() }
        try await poll({ (try? self.recorder.params(ChatTurnParams.self).count) == 1 }, "turn sent")
        let turn = RecordingChatSender.actionID(1)
        try await poll({ (try? self.copy.outgoing().sends.first?.turnActionID) == turn }, "turn kept")

        let second = center()
        let composed = ChatQuoteReply.compose(quotes: [ChatQuoteDraft(quote: "the SSO deadline", comment: "")], typed: "When?") ?? ""
        var queued = ChatsSnapshot()
        queued.queued = try queuedTurn(turn, conversation: 7, text: composed)
        second.apply(queued)
        XCTAssertEqual(second.sending.pending[7]?.text, composed)
        XCTAssertEqual(second.drafts.draft(7).text, "", "still on its way: nothing back yet")

        var refused = ChatsSnapshot()
        refused.failures = [turn: ChatActionFailure(reason: .conversationBusy, message: "This chat is busy.")]
        second.apply(refused)
        XCTAssertEqual(second.drafts.draft(7).text, "When?")
        XCTAssertEqual(second.drafts.draft(7).quotes.map(\.quote), ["the SSO deadline"])
        XCTAssertEqual(second.drafts.draft(7).notice, "This chat is busy.")
        let (_, reopened) = second.conversation(ChatRoute(id: 7))
        XCTAssertEqual(reopened.draft, "When?")
        XCTAssertEqual(reopened.quotes.map(\.quote), ["the SSO deadline"], "the quote comes back as a quote")
        XCTAssertNil(second.sending.pending[7])
        XCTAssertTrue(try copy.outgoing().sends.isEmpty)
    }

    func testATurnAppliedWhileTheAppWasDeadLeavesNothingBehind() async throws {
        let first = center()
        let composer = composer(first, ChatRoute(id: 7), text: "Hi")
        _ = Task { await composer.send() }
        try await poll({ (try? self.copy.outgoing().sends.first?.turnActionID) != nil }, "turn kept")
        let second = center()
        second.apply(ChatsSnapshot())
        XCTAssertEqual(second.drafts.draft(7).text, "", "gone from the outbox: applied, the feed has it")
        XCTAssertTrue(try copy.outgoing().sends.isEmpty)
    }

    /// A lost answer (no echo within the patience, the outbox took the turn back) goes again under the same client key
    /// (the hub hands it to the engine, which applies a key once); lost again, the composer waits for the chat to come
    /// back, then gives up with the text kept.
    func testALostEchoGivesTheTextBackAfterThePatience() async throws {
        let center = center()
        let composer = composer(center, ChatRoute(id: 7), text: "Hello")
        // On screen: the model hears the chat come back (or not) while a lost send waits.
        composer.conversation.start()
        defer { composer.conversation.stop() }
        try await poll({ (try? self.recorder.params(ChatFeedRequestParams.self).count) == 1 }, "the screen opened")
        let send = Task { await composer.send() }
        try await poll({ (try? self.recorder.params(ChatTurnParams.self).count) == 1 }, "turn sent")
        try await poll({ self.sleeper.requested.contains(ChatSendCoordinator.echoPatience) }, "patience")
        XCTAssertFalse(composer.canSend, "pending")
        sleeper.tick()
        try await poll({ (try? self.recorder.params(ChatTurnParams.self).count) == 2 }, "sent again")
        let turns = try recorder.params(ChatTurnParams.self)
        XCTAssertEqual(turns[0].clientKey, turns[1].clientKey, "the same send, never a second turn")
        try await poll({ self.sleeper.requested.filter { $0 == ChatSendCoordinator.echoPatience }.count == 2 }, "second patience")
        sleeper.tick()
        try await poll({ self.sleeper.requested.contains(ChatConversationModel.reconnectPatience) }, "waits for the chat")
        sleeper.tick()
        await send.value
        XCTAssertEqual(composer.draft, "Hello", "the text never left the composer")
        let turnIDs = recorder.sent.enumerated().filter { $0.element.kind == .chatTurn }.map { RecordingChatSender.actionID($0.offset + 1) }
        XCTAssertEqual(withdrawals, turnIDs, "each turn is taken back first")
        XCTAssertEqual(composer.line, ChatConversationModel.unreachableSendLine)
        XCTAssertNil(center.sending.pending[7])
        XCTAssertTrue(try copy.outgoing().sends.isEmpty)
    }

    /// A screen whose composer queued `text` behind a running answer; the answer then ends, so the queued send goes.
    private func queuedSendGoing(_ center: ChatsCenter, text: String) async throws -> ChatComposerModel {
        center.setGate(ChatsGateModel(ChatFixture.inputs()))
        let (conversation, composer) = center.conversation(ChatRoute(id: 7))
        center.register(composer, for: 7)
        let pending = ChatFeed.Message(id: 4, role: "assistant", text: "", status: "partial", createdAt: ChatFixture.now)
        conversation.store.apply(.snapshot(ChatFeed(
            conversation: ChatFeed.Conversation(id: 7, title: "Plan", lease: ChatFeed.Lease(owner: "desktop", turnID: "t4")),
            messages: [pending]
        )))
        composer.draft = text
        await composer.send()
        XCTAssertEqual(composer.queued.count, 1)
        let done = ChatFeed.Message(id: 4, role: "assistant", text: "Done.", status: "complete", createdAt: ChatFixture.now)
        conversation.store.apply(.snapshot(ChatFeed(conversation: ChatFeed.Conversation(id: 7, title: "Plan"), messages: [done])))
        try await poll({ (try? self.recorder.params(ChatTurnParams.self).count) == 1 }, "queued turn sent")
        try await poll({ self.sleeper.requested.contains(ChatSendCoordinator.echoPatience) }, "patience")
        return composer
    }

    /// The queued send's echo is lost twice (the screen is gone, so it gives up): what the shell keeps.
    private func loseTheQueuedSend() async throws {
        sleeper.tick()
        try await poll({ (try? self.recorder.params(ChatTurnParams.self).count) == 2 }, "sent again")
        try await poll({ self.sleeper.requested.filter { $0 == ChatSendCoordinator.echoPatience }.count == 2 }, "second patience")
        sleeper.tick()
    }

    /// The chat is popped while its queued send waits; the send comes back unanswered: the kept draft holds its text
    /// and key, and the composer built when the chat opens again sends it under that key.
    func testAQueuedSendLostAfterThePopKeepsTextAndKeyForTheReopenedChat() async throws {
        let center = center()
        let left = try await queuedSendGoing(center, text: "Later")
        left.leave()
        center.keepDraft(7, text: left.draft, quotes: left.quotes, clientKey: left.keptDraft.clientKey)
        try await loseTheQueuedSend()
        try await poll({ center.drafts.draft(7).text == "Later" }, "the kept draft holds it")
        let key = try XCTUnwrap(try recorder.params(ChatTurnParams.self).first?.clientKey)
        XCTAssertEqual(center.drafts.draft(7).clientKey, key)

        let (_, reopened) = center.conversation(ChatRoute(id: 7))
        XCTAssertEqual(reopened.draft, "Later")
        _ = Task { await reopened.send() }
        try await poll({ (try? self.recorder.params(ChatTurnParams.self).count) == 3 }, "sent from the reopened chat")
        XCTAssertEqual(try recorder.params(ChatTurnParams.self).last?.clientKey, key, "the same send, never a second turn")
    }

    /// The chat is popped and opened again while its queued send waits; the send then comes back unanswered: it
    /// lands in the open composer's field with its key, and the open screen's next keepDraft keeps it.
    func testAQueuedSendLostAfterReopeningLandsInTheOpenComposer() async throws {
        let center = center()
        let left = try await queuedSendGoing(center, text: "Later")
        left.leave()
        center.keepDraft(7, text: left.draft, quotes: left.quotes, clientKey: left.keptDraft.clientKey)
        let (_, reopened) = center.conversation(ChatRoute(id: 7))
        center.register(reopened, for: 7)
        // A rebuild of the open screen builds models SwiftUI throws away: they never take a late return.
        let (_, discarded) = center.conversation(ChatRoute(id: 7))
        try await loseTheQueuedSend()
        try await poll({ reopened.draft == "Later" }, "the open composer has it")
        XCTAssertEqual(discarded.draft, "")
        center.keepDraft(7, text: reopened.draft, quotes: reopened.quotes, clientKey: reopened.keptDraft.clientKey)
        XCTAssertEqual(center.drafts.draft(7).text, "Later")
        let key = try XCTUnwrap(try recorder.params(ChatTurnParams.self).first?.clientKey)
        XCTAssertEqual(reopened.keptDraft.clientKey, key)
    }

    /// Opened again and left again before the send comes back unanswered: the second composer has left too, so the
    /// late return goes to the kept draft with its key, not into a field nobody keeps.
    func testAQueuedSendLostAfterTheReopenedChatLeftToo() async throws {
        let center = center()
        let left = try await queuedSendGoing(center, text: "Later")
        left.leave()
        center.keepDraft(7, text: left.draft, quotes: left.quotes, clientKey: left.keptDraft.clientKey)
        let (_, reopened) = center.conversation(ChatRoute(id: 7))
        center.register(reopened, for: 7)
        reopened.leave()
        center.keepDraft(7, text: reopened.draft, quotes: reopened.quotes, clientKey: reopened.keptDraft.clientKey)
        try await loseTheQueuedSend()
        try await poll({ center.drafts.draft(7).text == "Later" }, "the kept draft holds it")
        let key = try XCTUnwrap(try recorder.params(ChatTurnParams.self).first?.clientKey)
        XCTAssertEqual(center.drafts.draft(7).clientKey, key)
    }

    /// A files-only queued message that comes back unanswered after the screen was left: its own files are back in
    /// the draft ahead of the staged ones. Alone it keeps its key; with newer files staged since, the draft is a new
    /// message and the key goes.
    func testALateReturnBesideNewerStagedFilesDropsItsKey() throws {
        for newer in [false, true] {
            let center = center()
            XCTAssertNil(center.attach(data: Data("notes".utf8), fileName: "notes.md", conversation: 7))
            let frozen = try XCTUnwrap(center.drafts.freezeStagedFiles(conversation: 7))
            if newer { XCTAssertNil(center.attach(data: Data("later".utf8), fileName: "later.md", conversation: 7)) }
            center.drafts.restoreFrozenFiles(frozen.key)
            let returned = ChatComposerDraft(hasShellFiles: true, frozenFileCount: 1, clientKey: "K")
            center.keepLateReturn(returned, conversation: 7, from: nil)
            XCTAssertEqual(center.drafts.draft(7).clientKey, newer ? nil : "K", "newer files staged: \(newer)")
        }
    }

    func testALateEchoTheOutboxCannotTakeBackIsHonoured() async throws {
        withdrawal = .onItsWay
        let center = center()
        let composer = composer(center, ChatRoute(id: 7), text: "Hello")
        let send = Task { await composer.send() }
        try await poll({ (try? self.recorder.params(ChatTurnParams.self).count) == 1 }, "turn sent")
        try await poll({ self.sleeper.requested.contains(ChatSendCoordinator.echoPatience) }, "patience")
        sleeper.tick()
        try await poll({ center.sending.pending[7]?.isStalled == true }, "stalled")
        XCTAssertEqual(composer.draft, "Hello", "the hub may have it: the send waits, the text stays")
        XCTAssertFalse(composer.canSend, "never sent twice")
        XCTAssertEqual(center.hold(7, composerSending: composer.isSending, host: .mac), "Waiting for your Mac…")
        // Opened again meanwhile, the screen's composer holds Send too.
        let (_, reopened) = center.conversation(ChatRoute(id: 7))
        reopened.draft = "Hello"
        reopened.hold = center.hold(7, composerSending: reopened.isSending, host: .mac)
        XCTAssertFalse(reopened.canSend)
        XCTAssertEqual(reopened.line, "Waiting for your Mac…")

        var echo = ActionRequestPayload(id: RecordingChatSender.actionID(1), kind: .chatTurn, entityID: nil, createdAt: ChatFixture.now)
        echo.status = .applied
        echo.result = ["user_message_id": .integer(41)]
        center.receiveApplied(echo)
        await send.value
        XCTAssertEqual(center.sending.pending[7]?.isApplied, true, "marked sent")
        XCTAssertNil(center.hold(7, composerSending: false, host: .mac))
        XCTAssertEqual(composer.draft, "")
        XCTAssertTrue(try copy.outgoing().sends.isEmpty)
    }

    /// The provisional bubble's stage across a stall (spec 2026-12-13-phone-live-feedback §5): waiting for the host
    /// while the turn is stalled, then "picked up" once applied, with the feed still behind — never back to Sending.
    func testAStalledSendWaitsForTheHostThenIsPickedUpWhileTheFeedIsBehind() async throws {
        withdrawal = .onItsWay
        let center = center()
        center.setGate(ChatsGateModel(ChatFixture.inputs()))
        let (conversation, composer) = center.conversation(ChatRoute(id: 7))
        composer.draft = "Hello"
        let send = Task { await composer.send() }
        try await poll({ (try? self.recorder.params(ChatTurnParams.self).count) == 1 }, "turn sent")
        let key = try XCTUnwrap(composer.inFlightKey)
        XCTAssertEqual(center.stage(clientKey: key), .sending)
        try await poll({ self.sleeper.requested.contains(ChatSendCoordinator.echoPatience) }, "patience")
        sleeper.tick()
        try await poll({ center.sending.pending[7]?.isStalled == true }, "stalled")
        XCTAssertEqual(center.stage(clientKey: key), .waitingForHost)
        let stalled = conversation.feedContext(composer: composer, partActions: ChatPartActions())
        XCTAssertEqual(stalled.provisional?.turn.text, "Hello", "the phone draws the bubble at once")
        XCTAssertEqual(stalled.provisional?.caption, "Waiting for your Mac…")

        center.receiveApplied(applied(1, .chatTurn, [
            "user_message_id": .integer(41), "assistant_message_id": .integer(42), "turn_id": .string("t-1")
        ]))
        await send.value
        XCTAssertEqual(center.sending.pending[7]?.isApplied, true, "applied; the feed has not got message 41 yet")
        XCTAssertEqual(composer.provisional?.userMessageID, 41)
        XCTAssertEqual(center.stage(clientKey: key), .received, "the outbox row is gone, the stage stays picked up")
        let applied = conversation.feedContext(composer: composer, partActions: ChatPartActions())
        XCTAssertEqual(applied.provisional?.caption, ChatProvisionalTurn.receivedLine)
    }

    /// A first send stalls before its conversation exists (`chat_new`, no id, no Send hold): the bubble still says
    /// it waits for the host.
    func testAStalledFirstSendWaitsForTheHost() async throws {
        withdrawal = .onItsWay
        let center = center()
        center.setGate(ChatsGateModel(ChatFixture.inputs()))
        let (conversation, composer) = center.conversation(.new)
        composer.draft = "Hello"
        let send = Task { await composer.send() }
        try await poll({ !((try? self.recorder.params(ChatNewParams.self)) ?? []).isEmpty }, "chat_new")
        let key = try XCTUnwrap(composer.inFlightKey)
        try await poll({ self.sleeper.requested.contains(ChatSendCoordinator.echoPatience) }, "patience")
        sleeper.tick()
        try await poll({ center.sending.pending[0]?.isStalled == true }, "stalled")
        XCTAssertNil(conversation.conversationID, "no conversation yet")
        XCTAssertEqual(center.stage(clientKey: key), .waitingForHost)
        XCTAssertEqual(conversation.feedContext(composer: composer, partActions: ChatPartActions()).provisional?.caption,
                       "Waiting for your Mac…")
        center.receiveApplied(applied(1, .chatNew, ["conversation_id": .integer(88)]))
        try await poll({ conversation.conversationID == 88 }, "created")
        try await poll({ (try? self.recorder.params(ChatTurnParams.self).count) == 1 }, "its turn goes into the new chat")
        center.receiveApplied(applied(2, .chatTurn, [
            "user_message_id": .integer(41), "assistant_message_id": .integer(42), "turn_id": .string("t-1")
        ]))
        let sent = await send.value
        XCTAssertTrue(sent)
        XCTAssertEqual(center.stage(clientKey: key), .received)
    }

    func testRecoveryFindsAQueuedTurnTheKeptSendNeverHeardOf() async throws {
        try copy.saveOutgoing(ChatOutgoingSend(
            clientKey: "k1", conversationID: 7, mode: "send", messageID: nil, text: "Hi there", draftText: "Hi there", quotes: [],
            files: [], createdAt: ChatFixture.now
        ))
        withdrawal = .onItsWay
        let center = center()
        var snapshot = ChatsSnapshot()
        snapshot.queued = try queuedTurn("turn-9", conversation: 7, text: "Hi there")
        center.apply(snapshot)
        XCTAssertEqual(center.drafts.draft(7).text, "", "the outbox holds it: no Couldn't send")
        XCTAssertEqual(center.sending.pending[7]?.text, "Hi there")
        XCTAssertEqual(center.hold(7, composerSending: false, host: .mac), "Waiting for your Mac…", "shown, and Send held")
        XCTAssertEqual(try copy.outgoing().sends.first?.turnActionID, "turn-9")
        XCTAssertEqual(center.stage(clientKey: "k1"), .waitingForHost, "a recovered send waits for the host")
        XCTAssertEqual(center.stage(clientKey: "other"), .sending)

        try await poll({ self.sleeper.requested.contains(ChatSendCoordinator.echoPatience) }, "patience")
        sleeper.tick()
        try await poll({ center.sending.pending[7]?.isStalled == true }, "stalled, not given back")
        var echo = ActionRequestPayload(id: "turn-9", kind: .chatTurn, entityID: nil, createdAt: ChatFixture.now)
        echo.status = .applied
        center.receiveApplied(echo)
        XCTAssertNil(center.sending.pending[7])
        XCTAssertEqual(center.drafts.draft(7).text, "")
        XCTAssertTrue(try copy.outgoing().sends.isEmpty)
    }

    /// B1: a kept send that no longer decodes is dropped (by key, after a log line) and never stops the readable
    /// ones from coming back.
    func testAnUndecodableKeptSendIsDroppedAndTheRestRecovered() async throws {
        let path = NSTemporaryDirectory() + "chat-copy-\(UUID().uuidString).sqlite"
        defer { try? FileManager.default.removeItem(atPath: path) }
        copy = try ChatOfflineCopy(path: path)
        try copy.saveOutgoing(ChatOutgoingSend(
            clientKey: "good", conversationID: 7, mode: "send", messageID: nil, text: "Hi there", draftText: "Hi there", quotes: [],
            files: [], createdAt: ChatFixture.now
        ))
        let raw = try DatabaseQueue(path: path)
        try await raw.write { try $0.execute(sql: "INSERT INTO chat_outgoing (client_key, body) VALUES ('bad', x'00ff')") }
        let kept = try copy.outgoing()
        XCTAssertEqual(kept.sends.map(\.clientKey), ["good"])
        XCTAssertEqual(kept.undecodableKeys, ["bad"])

        let center = center()
        center.apply(ChatsSnapshot())
        XCTAssertEqual(center.drafts.draft(7).text, "Hi there", "the readable send comes back")
        let left = try await raw.read { try String.fetchAll($0, sql: "SELECT client_key FROM chat_outgoing") }
        XCTAssertFalse(left.contains("bad"), "the unreadable row is deleted")
    }

    /// B1: a copy whose kept sends cannot be read recovers nothing and deletes nothing.
    func testAKeptSendReadFailureDeletesNothing() async throws {
        let path = NSTemporaryDirectory() + "chat-copy-\(UUID().uuidString).sqlite"
        defer { try? FileManager.default.removeItem(atPath: path) }
        copy = try ChatOfflineCopy(path: path)
        try copy.saveOutgoing(ChatOutgoingSend(
            clientKey: "k1", conversationID: 7, mode: "send", messageID: nil, text: "Hi there", draftText: "Hi there", quotes: [],
            files: [], createdAt: ChatFixture.now
        ))
        let raw = try DatabaseQueue(path: path)
        try await raw.write { try $0.execute(sql: "ALTER TABLE chat_outgoing RENAME TO chat_outgoing_away") }
        XCTAssertThrowsError(try copy.outgoing())
        let center = center()
        center.apply(ChatsSnapshot())
        XCTAssertEqual(center.drafts.draft(7).text, "", "nothing recovered")
        try await raw.write { try $0.execute(sql: "ALTER TABLE chat_outgoing_away RENAME TO chat_outgoing") }
        XCTAssertEqual(try copy.outgoing().sends.map(\.clientKey), ["k1"], "the row waits for a launch that can read it")
    }

    /// n5: an applied chat_turn no send here waits for is not held once no send is in flight.
    func testEarlyEchoesArePrunedWhenASendEnds() async throws {
        let center = center()
        center.receiveApplied(applied(99, .chatTurn, [:]))
        XCTAssertEqual(center.sending.earlyEchoCount, 1)
        let composer = composer(center, ChatRoute(id: 7), text: "Hello")
        let send = Task { await composer.send() }
        try await poll({ (try? self.recorder.params(ChatTurnParams.self).count) == 1 }, "turn sent")
        let turn = try XCTUnwrap(recorder.sent.firstIndex { $0.kind == .chatTurn }) + 1
        center.receiveApplied(applied(turn, .chatTurn, ["user_message_id": .integer(5)]))
        await send.value
        try await poll({ center.sending.earlyEchoCount == 0 }, "pruned when the send ended")
    }

    func testAnAppliedUploadDropsItsPlaintext() async throws {
        var uploaded: [ChatAttachmentUploadPayload] = []
        let center = center(uploads: ChatUploads { payload, _ in uploaded.append(payload) })
        let composer = composer(center, ChatRoute(id: 7), text: "Read")
        XCTAssertNil(center.attach(data: Data("notes".utf8), fileName: "notes.md", conversation: 7))
        let file = try XCTUnwrap(center.drafts.draft(7).attachments.first?.file)
        XCTAssertTrue(FileManager.default.fileExists(atPath: file.path))
        _ = Task { await composer.send() }
        try await poll({ uploaded.count == 1 }, "uploaded")
        var echo = try XCTUnwrap(uploaded.first)
        echo.status = .applied
        echo.attachmentID = 5
        center.sending.receiveUpload(echo)
        try await poll({ (try? self.recorder.params(ChatTurnParams.self).count) == 1 }, "turn")
        XCTAssertEqual(try recorder.params(ChatTurnParams.self).first?.attachmentIDs, [5])
        XCTAssertFalse(FileManager.default.fileExists(atPath: file.path), "the plaintext goes once the hub holds the file")
    }

    // MARK: - #3015: the draft's files across a relaunch

    /// A refusal on chat 7 after its file reached the hub (501): the pill stays uploaded in the draft.
    private func refusedAfterTheUpload(_ center: ChatsCenter, reason: ActionReason = .conversationBusy) async throws {
        let composer = composer(center, ChatRoute(id: 7), text: "Read this")
        XCTAssertNil(center.attach(data: Data("notes".utf8), fileName: "notes.md", conversation: 7))
        let send = Task { await composer.send() }
        try await poll({ self.uploads.count == 1 }, "upload sent")
        var echo = try XCTUnwrap(uploads.first)
        echo.status = .applied
        echo.attachmentID = 501
        center.sending.receiveUpload(echo)
        try await poll({ (try? self.recorder.params(ChatTurnParams.self).count) == 1 }, "turn sent")
        var snapshot = center.snapshot
        snapshot.failures = [RecordingChatSender.actionID(1): ChatActionFailure(reason: reason, message: "This chat is answering on the Mac.")]
        center.apply(snapshot)
        await send.value
    }

    private var uploads: [ChatAttachmentUploadPayload] = []
    private var recordingUploads: ChatUploads { ChatUploads { [weak self] payload, _ in self?.uploads.append(payload) } }

    /// A file the hub holds survives a relaunch as its pill, uploaded under its id: the next send names it, no upload.
    func testAnUploadedFileSurvivesARelaunch() async throws {
        let first = center(uploads: recordingUploads)
        try await refusedAfterTheUpload(first)
        XCTAssertEqual(first.drafts.draft(7).attachments.map(\.state), [.uploaded(501)])
        XCTAssertTrue(try copy.outgoing().sends.isEmpty, "the refused send is no longer kept")

        let second = center(uploads: recordingUploads)
        XCTAssertEqual(second.drafts.draft(7).attachments.map(\.name), ["notes.md"])
        XCTAssertEqual(second.drafts.draft(7).attachments.map(\.state), [.uploaded(501)])
        let composer = composer(second, ChatRoute(id: 7), text: "Read this again")
        let send = Task { await composer.send() }
        try await poll({ (try? self.recorder.params(ChatTurnParams.self).count) == 2 }, "second turn sent")
        XCTAssertEqual(try recorder.params(ChatTurnParams.self).last?.attachmentIDs, [501])
        XCTAssertEqual(uploads.count, 1, "no second upload")
        second.receiveApplied(applied(2, .chatTurn, ["user_message_id": .integer(6)]))
        await send.value
        XCTAssertTrue(second.drafts.draft(7).attachments.isEmpty)
        XCTAssertTrue(center().drafts.draft(7).attachments.isEmpty, "an applied send's files do not come back after a relaunch")
    }

    /// #3015: after a relaunch the hub refuses the kept file as gone (`attachment_missing`): its pill goes with the
    /// expired line; the text stays.
    func testAKeptFileTheHubDroppedGoesWithTheExpiredLine() async throws {
        try await refusedAfterTheUpload(center(uploads: recordingUploads))
        let second = center(uploads: recordingUploads)
        let composer = composer(second, ChatRoute(id: 7), text: "Read this again")
        let send = Task { await composer.send() }
        try await poll({ (try? self.recorder.params(ChatTurnParams.self).count) == 2 }, "second turn sent")
        var snapshot = second.snapshot
        snapshot.failures = [RecordingChatSender.actionID(2): ChatActionFailure(reason: .attachmentMissing, message: "An attached file is gone")]
        second.apply(snapshot)
        await send.value
        XCTAssertTrue(second.drafts.draft(7).attachments.isEmpty, "the gone pill goes")
        XCTAssertEqual(composer.line, TuneChatClient.filesExpiredLine)
        XCTAssertEqual(composer.draft, "Read this again")
        XCTAssertTrue(center().drafts.draft(7).attachments.isEmpty, "and stays gone after another relaunch")
    }

    /// A staged file not uploaded yet survives a relaunch while its plaintext does; one whose plaintext went does not;
    /// a removed pill stays removed.
    func testAStagedFileSurvivesARelaunchWhileItsPlaintextDoes() throws {
        let first = center()
        XCTAssertNil(first.attach(data: Data("kept".utf8), fileName: "kept.md", conversation: 7))
        XCTAssertNil(first.attach(data: Data("gone".utf8), fileName: "gone.md", conversation: 7))
        XCTAssertNil(first.attach(data: Data("removed".utf8), fileName: "removed.md", conversation: 7))
        let files = first.drafts.draft(7).attachments
        first.removeAttachment(files[2].id, conversation: 7)
        ChatAttachmentPrep.discard(files[1].file)

        let second = center()
        XCTAssertEqual(second.drafts.draft(7).attachments.map(\.name), ["kept.md"])
        XCTAssertEqual(second.drafts.draft(7).attachments.map(\.state), [.ready])
        XCTAssertEqual(second.drafts.draft(7).attachments.first?.file, files[0].file)
    }

    /// Chat 7 sent "Read this" with notes.md (uploaded as 501), its turn kept with an id, later.md added meanwhile; then
    /// the app is killed before the applied echo.
    private func killedAfterTheTurnLeft() async throws {
        let first = center(uploads: recordingUploads)
        let composer = composer(first, ChatRoute(id: 7), text: "Read this")
        XCTAssertNil(first.attach(data: Data("notes".utf8), fileName: "notes.md", conversation: 7))
        _ = Task { await composer.send() }
        try await poll({ self.uploads.count == 1 }, "upload sent")
        var echo = try XCTUnwrap(uploads.first)
        echo.status = .applied
        echo.attachmentID = 501
        first.sending.receiveUpload(echo)
        try await poll({ (try? self.copy.outgoing().sends.first?.turnActionID) != nil }, "turn kept")
        XCTAssertNil(first.attach(data: Data("later".utf8), fileName: "later.md", conversation: 7))
    }

    /// The turn was applied while the app was dead (gone from the outbox): the sent file does not come back as a pill
    /// (the next send would carry a consumed id); the one added meanwhile stays.
    func testATurnAppliedWhileDeadTakesItsFilesAlong() async throws {
        try await killedAfterTheTurnLeft()
        let second = center()
        second.apply(ChatsSnapshot())
        XCTAssertEqual(second.drafts.draft(7).attachments.map(\.name), ["later.md"])
        XCTAssertEqual(center().drafts.draft(7).attachments.map(\.name), ["later.md"], "and after another relaunch")
    }

    /// The turn is still in the outbox at the relaunch and its echo comes later: the same.
    func testARecoveredTurnAppliedLaterTakesItsFilesAlong() async throws {
        try await killedAfterTheTurnLeft()
        let turn = try XCTUnwrap(try copy.outgoing().sends.first?.turnActionID)
        let second = center()
        var snapshot = ChatsSnapshot()
        snapshot.queued = try queuedTurn(turn, conversation: 7, text: "Read this")
        second.apply(snapshot)
        var echo = ActionRequestPayload(id: turn, kind: .chatTurn, entityID: nil, createdAt: ChatFixture.now)
        echo.status = .applied
        second.receiveApplied(echo)
        XCTAssertEqual(second.drafts.draft(7).attachments.map(\.name), ["later.md"])
        XCTAssertEqual(center().drafts.draft(7).attachments.map(\.name), ["later.md"], "and after another relaunch")
    }

    /// The turn the app was killed after came back refused as `attachment_missing`: the text comes back with the expired
    /// line, the sent file does not (it would be refused again); the one added meanwhile stays.
    func testATurnRefusedForGoneFilesWhileDeadGivesTheTextBackWithoutThem() async throws {
        try await killedAfterTheTurnLeft()
        let turn = try XCTUnwrap(try copy.outgoing().sends.first?.turnActionID)
        let second = center()
        var snapshot = ChatsSnapshot()
        snapshot.failures = [turn: ChatActionFailure(reason: .attachmentMissing, message: "An attached file is gone")]
        second.apply(snapshot)
        XCTAssertEqual(second.drafts.draft(7).text, "Read this")
        XCTAssertEqual(second.drafts.draft(7).notice, TuneChatClient.filesExpiredLine)
        XCTAssertEqual(second.drafts.draft(7).attachments.map(\.name), ["later.md"])
    }

    /// Killed mid-upload with a pill added during the send: the kept send and the kept pills come back once each, the
    /// later pill after the send's own.
    func testAKillMidUploadGivesEachPillBackOnce() async throws {
        let first = center(uploads: recordingUploads)
        let composer = composer(first, ChatRoute(id: 7), text: "Read this")
        XCTAssertNil(first.attach(data: Data("notes".utf8), fileName: "notes.md", conversation: 7))
        _ = Task { await composer.send() }
        try await poll({ self.uploads.count == 1 }, "upload sent")
        XCTAssertNil(first.attach(data: Data("later".utf8), fileName: "later.md", conversation: 7))

        let second = center()
        second.apply(ChatsSnapshot())
        XCTAssertEqual(second.drafts.draft(7).text, "Read this")
        XCTAssertEqual(second.drafts.draft(7).attachments.map(\.name), ["notes.md", "later.md"])
        XCTAssertTrue(second.drafts.draft(7).attachments.allSatisfy { $0.state == .ready })
    }
}

/// The prefetch asks the hub session whether the hub answers (fix round 1), needs a fresh record to free its slot,
/// and steps again after its patience; the copy's writes land in order.
@MainActor
final class ChatPrefetchReachabilityTests: XCTestCase {
    func testThePrefetchFollowsTheSessionsReachabilityWithNoScreen() async throws {
        let recorder = RecordingChatSender()
        let center = ChatsCenter(sender: recorder.sender, now: { ChatFixture.now }, sleep: { _ in try await Task.sleep(for: .seconds(86_400)) })
        var reachable = false
        center.setReachability { reachable }
        center.apply(ChatsSnapshot(list: ChatList(conversations: [ChatFixture.conversation(1), ChatFixture.conversation(2, ago: 120)])))
        await Task.yield()
        XCTAssertTrue(recorder.sent.isEmpty, "the hub sleeps: nothing")
        reachable = true
        center.stepPrefetch()
        try await poll({ recorder.sent.count == 1 }, "prefetch")
        XCTAssertEqual(try recorder.params(ChatFeedRequestParams.self).first?.purpose, .prefetch)
    }

    func testAHeldRecordDoesNotFreeTheSlotAFreshOneDoes() async throws {
        let recorder = RecordingChatSender()
        let sleeper = TickSleeper()
        defer { sleeper.cancelAll() }
        let center = ChatsCenter(sender: recorder.sender, now: { ChatFixture.now }, sleep: { try await sleeper.sleep($0) })
        let list = ChatList(conversations: [ChatFixture.conversation(1), ChatFixture.conversation(2, ago: 120)])
        var snapshot = ChatsSnapshot(list: list)
        snapshot.feeds[1] = ChatFixture.entry(ChatFixture.feed(1, messages: [ChatFixture.message(1)]))
        center.apply(snapshot)
        center.setReachability { true }
        try await poll({ recorder.sent.count == 1 }, "first prefetch")
        XCTAssertEqual(center.prefetch.inFlight?.id, 1)
        snapshot.searches = ["x": ChatSearch(query: "x", hits: [])]
        center.apply(snapshot)
        XCTAssertEqual(center.prefetch.inFlight?.id, 1, "the record it already held is no answer")
        snapshot.feeds[1] = ChatFixture.entry(ChatFixture.feed(1, messages: [ChatFixture.message(1), ChatFixture.message(2)]))
        center.apply(snapshot)
        try await poll({ recorder.sent.count == 2 }, "fresh record: the next one goes")
        XCTAssertEqual(try recorder.params(ChatFeedRequestParams.self).last?.conversationID, 2)

        try await poll({ sleeper.requested.filter { $0 == .seconds(ChatPrefetcher.patience) }.count == 2 }, "patience")
        sleeper.tick()
        try await poll({ center.prefetch.inFlight == nil }, "the unanswered one stops holding the line")
    }

    func testCopyWritesLandInOrder() async throws {
        let copy = try ChatOfflineCopy(path: nil)
        let center = ChatsCenter(sender: RecordingChatSender().sender, copy: copy)
        for count in 1...5 {
            let json: [String: Any] = [
                "conversation": ["id": 1, "title": "T"],
                "messages": (1...count).map { ["id": $0, "role": "assistant", "text": "m\($0)", "created_at": 1_800_000_000] }
            ]
            let payload = try JSONSerialization.data(withJSONObject: json)
            var snapshot = center.snapshot
            snapshot.feeds[1] = ChatFeedEntry(feed: try ChatFeed.decode(payload: payload), payload: payload)
            center.apply(snapshot)
        }
        await center.copyWritesDone()
        XCTAssertEqual(try copy.held(conversationID: 1)?.feed?.messages.count, 5, "the newest snapshot is the one kept")
    }
}

/// Fix round 1's small screen rules.
final class ChatScreenTextTests: XCTestCase {
    func testTheNavChipWhileTheHubIsAway() {
        XCTAssertNil(ChatNavChip(mac: .online, relayUnreachable: false))
        XCTAssertEqual(ChatNavChip(mac: .asleep(lastSeen: ChatFixture.now), relayUnreachable: false)?.word, "asleep")
        XCTAssertEqual(ChatNavChip(mac: .offline, relayUnreachable: false)?.word, "offline")
        XCTAssertEqual(ChatNavChip(mac: .online, relayUnreachable: true)?.word, "offline")
    }
}
