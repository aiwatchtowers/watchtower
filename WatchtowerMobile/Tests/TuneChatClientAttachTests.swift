import ChatUI
import ChatWire
import SwiftUI
import WatchtowerKit
@testable import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// Files in the Watchman chat on the iPhone (Watchman chat attachments spec, P1): the draft's pills upload before the
/// `tune_turn` and go as its `attachment_ids`; `attachment_missing` drops the files that turn carried and keeps the
/// text, any other refusal keeps both; a sealed upload from `ChatUI` goes the main chat's way. The Inbox Tune sheet takes no files.
@MainActor
final class TuneChatClientAttachTests: XCTestCase {
    private var sleeper: TickSleeper!
    private var recorder: RecordingChatSender!
    private var uploaded: [ChatAttachmentUploadPayload] = []
    private static let phone = "PHONE-0000-4000-8000-000000000001"
    private static let chat: Int64 = 9

    override func setUp() async throws {
        sleeper = TickSleeper()
        recorder = RecordingChatSender()
        uploaded = []
    }

    override func tearDown() async throws {
        sleeper.cancelAll()
    }

    private func center() -> ChatsCenter {
        ChatFixture.center(recorder, sleeper: sleeper, uploads: ChatUploads { [weak self] payload, _ in self?.uploaded.append(payload) })
    }

    private func applied(_ index: Int, _ kind: ActionKind, _ result: [String: JSONValue]) -> ActionRequestPayload {
        var echo = ActionRequestPayload(id: RecordingChatSender.actionID(index), kind: kind, entityID: nil, createdAt: ChatFixture.now)
        echo.status = .applied
        echo.result = result
        return echo
    }

    private func refuse(_ center: ChatsCenter, _ index: Int, _ reason: ActionReason?, _ message: String) {
        var snapshot = center.snapshot
        snapshot.failures[RecordingChatSender.actionID(index)] = ChatActionFailure(reason: reason, message: message)
        center.apply(snapshot)
    }

    private static func inputs() -> ChatsGateInputs {
        ChatFixture.inputs(heartbeat: nil, grant: ChatFixture.grant(chat: true, device: phone), mac: .online)
    }

    /// A session's Watchman chat on screen, its `watchman_chat_start` answered with chat 9.
    private func openedWatchman(_ center: ChatsCenter) async throws -> InboxTuneSession {
        let made = center.watchmanChat(sessionID: 412, targetID: 318, deviceID: Self.phone)
        made.setVisible(true)
        made.follow(Self.inputs())
        addTeardownBlock { @MainActor in made.setVisible(false) }
        let started = { self.recorder.sent.firstIndex { $0.kind == .watchmanChatStart } }
        try await pollBounded({ started() != nil }, "watchman_chat_start sent")
        center.receiveApplied(applied(try XCTUnwrap(started()) + 1, .watchmanChatStart, ["conversation_id": .integer(Self.chat)]))
        try await pollBounded({ made.conversation.conversationID == Self.chat && made.conversation.reachability == .connected }, "on chat 9")
        return made
    }

    /// A file staged in the chat's draft, then the composer's Send; returns once the upload is on its way.
    private func sendWithAFile(_ center: ChatsCenter, _ made: InboxTuneSession, _ text: String) async throws -> Task<Bool, Never> {
        XCTAssertNil(center.attach(data: Data("notes".utf8), fileName: "notes.md", conversation: Self.chat))
        made.composer.hasShellAttachments = true
        made.composer.draft = text
        let send = Task { await made.composer.send() }
        try await pollBounded({ self.uploaded.count == 1 }, "upload sent")
        XCTAssertEqual(uploaded.first?.conversationID, Self.chat)
        XCTAssertTrue(try recorder.params(TuneTurnParams.self).isEmpty, "the turn waits for the upload")
        var echo = try XCTUnwrap(uploaded.first)
        echo.status = .applied
        echo.attachmentID = 501
        center.sending.receiveUpload(echo)
        try await pollBounded({ (try? self.recorder.params(TuneTurnParams.self).count) == 1 }, "tune_turn sent")
        return send
    }

    private func turnIndex() throws -> Int {
        try XCTUnwrap(recorder.sent.firstIndex { $0.kind == .tuneTurn }) + 1
    }

    private func finished(_ task: Task<Bool, Never>) async throws -> Bool {
        let box = SentBox()
        Task { @MainActor in
            box.sent = await task.value
            box.done = true
        }
        try await pollBounded({ box.done }, "the send finished")
        return box.sent
    }

    func testStagedFilesUploadThenGoAsTheTurnsIDs() async throws {
        let center = center()
        let made = try await openedWatchman(center)
        let send = try await sendWithAFile(center, made, "Read this")
        let turn = try XCTUnwrap(try recorder.params(TuneTurnParams.self).first)
        XCTAssertEqual(turn.attachmentIDs, [501])
        XCTAssertEqual(turn.conversationID, Self.chat)
        center.receiveApplied(applied(try turnIndex(), .tuneTurn, ["owner_message_id": .integer(40)]))
        let sent = try await finished(send)
        XCTAssertTrue(sent)
        XCTAssertEqual(made.composer.draft, "")
        XCTAssertTrue(center.drafts.draft(Self.chat).attachments.isEmpty, "the sent pills leave the draft")
    }

    func testATurnWithoutFilesCarriesNoIDs() async throws {
        let center = center()
        let made = try await openedWatchman(center)
        made.composer.draft = "Hi"
        let send = Task { await made.composer.send() }
        try await pollBounded({ (try? self.recorder.params(TuneTurnParams.self).count) == 1 }, "tune_turn sent")
        let turn = try XCTUnwrap(recorder.sent.first { $0.kind == .tuneTurn })
        XCTAssertNil(turn.params["attachment_ids"])
        XCTAssertTrue(uploaded.isEmpty)
        center.receiveApplied(applied(try turnIndex(), .tuneTurn, ["owner_message_id": .integer(40)]))
        _ = try await finished(send)
    }

    func testMissingFilesDropPillsKeepText() async throws {
        let center = center()
        let made = try await openedWatchman(center)
        let send = try await sendWithAFile(center, made, "Read this")
        refuse(center, try turnIndex(), .attachmentMissing, "An attached file is gone")
        let sent = try await finished(send)
        XCTAssertFalse(sent)
        XCTAssertEqual(made.composer.draft, "Read this", "the text comes back")
        XCTAssertTrue(center.drafts.draft(Self.chat).attachments.isEmpty, "the sent pill goes")
        XCTAssertEqual(made.composer.line, TuneChatClient.filesExpiredLine)
        XCTAssertEqual(TuneChatClient.filesExpiredLine, "Attached files expired — attach them again")
    }

    /// Only the files the refused turn carried go: a pill added while the send was on its way stays.
    func testMissingFilesKeepAPillAddedDuringTheSend() async throws {
        let center = center()
        let made = try await openedWatchman(center)
        let send = try await sendWithAFile(center, made, "Read this")
        XCTAssertNil(center.attach(data: Data("later".utf8), fileName: "later.md", conversation: Self.chat))
        refuse(center, try turnIndex(), .attachmentMissing, "An attached file is gone")
        _ = try await finished(send)
        XCTAssertEqual(center.drafts.draft(Self.chat).attachments.map(\.name), ["later.md"], "the later pill stays")
        XCTAssertEqual(made.composer.line, TuneChatClient.filesExpiredLine)
    }

    /// #3015: an applied turn takes only its own files out of the draft; a pill added while it was on its way stays.
    func testAnAppliedTurnKeepsAPillAddedDuringTheSend() async throws {
        let center = center()
        let made = try await openedWatchman(center)
        let send = try await sendWithAFile(center, made, "Read this")
        XCTAssertNil(center.attach(data: Data("later".utf8), fileName: "later.md", conversation: Self.chat))
        center.receiveApplied(applied(try turnIndex(), .tuneTurn, ["owner_message_id": .integer(40)]))
        _ = try await finished(send)
        XCTAssertEqual(center.drafts.draft(Self.chat).attachments.map(\.name), ["later.md"], "the later pill stays")
    }

    /// #3015: the Watchman chat takes at most 32 files a send, as the hub's `tune_turn` does.
    func testAWatchmanDraftOverTheCapIsRefusedAtSend() async throws {
        let center = center()
        let made = try await openedWatchman(center)
        let files = (0...ComposerAttachment.fileLimit).map {
            ComposerAttachment(id: "f\($0)", name: "f\($0).md", mime: "text/markdown", size: 1, file: URL(fileURLWithPath: "/nonexistent/f\($0).md"))
        }
        center.drafts.update(Self.chat) { $0.attachments = files }
        made.composer.hasShellAttachments = true
        made.composer.draft = "Read these"
        let sent = try await finished(Task { await made.composer.send() })
        XCTAssertFalse(sent)
        XCTAssertEqual(made.composer.line, ComposerAttachment.fileLimitNotice)
        XCTAssertTrue(uploaded.isEmpty)
        XCTAssertTrue(try recorder.params(TuneTurnParams.self).isEmpty)
    }

    /// A queued message's refusal drops its own frozen files, never the pills of the next message in the field.
    func testMissingFilesOfAQueuedMessageLeaveTheFieldsPills() async throws {
        let center = center()
        let made = try await openedWatchman(center)
        XCTAssertNil(center.attach(data: Data("notes".utf8), fileName: "notes.md", conversation: Self.chat))
        let frozen = try XCTUnwrap(center.drafts.freezeStagedFiles(conversation: Self.chat))
        XCTAssertNil(center.attach(data: Data("next".utf8), fileName: "next.md", conversation: Self.chat))
        let request = ChatTurnRequest(
            conversationID: Self.chat, mode: .send, text: "Read this", clientKey: "queued-1",
            draft: ChatTurnDraft(text: "Read this", frozenFilesKey: frozen.key, queued: true))
        let answer = Task { try await made.client.send(.turn(request)) }
        try await pollBounded({ self.uploaded.count == 1 }, "the frozen file uploads")
        var echo = try XCTUnwrap(uploaded.first)
        echo.status = .applied
        echo.attachmentID = 502
        center.sending.receiveUpload(echo)
        try await pollBounded({ (try? self.recorder.params(TuneTurnParams.self).count) == 1 }, "tune_turn sent")
        refuse(center, try turnIndex(), .attachmentMissing, "An attached file is gone")
        let echoed = try await answer.value
        XCTAssertEqual(echoed, .refused(code: "attachment_missing", message: TuneChatClient.filesExpiredLine))
        XCTAssertEqual(center.drafts.draft(Self.chat).attachments.map(\.name), ["next.md"], "the field's draft keeps its pill")
        XCTAssertTrue(center.drafts.frozenFiles(frozen.key).isEmpty, "the queued message's files go")
    }

    /// Files alone are a message in the Watchman chat (#3014 B4, turned around by intent from
    /// `testWatchmanSendNeedsTextBesideTheFiles`): the turn goes with blank text and the files' ids. The Inbox Tune
    /// sheet takes no files, so its Send still needs text.
    func testWatchmanFilesWithoutTextAreSent() async throws {
        let center = center()
        let made = try await openedWatchman(center)
        XCTAssertFalse(made.composer.filesNeedText)
        XCTAssertNil(center.attach(data: Data("notes".utf8), fileName: "notes.md", conversation: Self.chat))
        made.composer.hasShellAttachments = true
        XCTAssertTrue(made.composer.canSend, "files without text")
        made.composer.hasShellAttachments = false
        center.drafts.draft(Self.chat).attachments.forEach { center.removeAttachment($0.id, conversation: Self.chat) }
        XCTAssertFalse(made.composer.canSend, "nothing at all is no message")

        let send = try await sendWithAFile(center, made, "")
        let turn = try XCTUnwrap(try recorder.params(TuneTurnParams.self).first)
        XCTAssertEqual(turn.text, "")
        XCTAssertEqual(turn.attachmentIDs, [501])
        center.receiveApplied(applied(try turnIndex(), .tuneTurn, ["owner_message_id": .integer(40)]))
        let sent = try await finished(send)
        XCTAssertTrue(sent)
        XCTAssertTrue(center.drafts.draft(Self.chat).attachments.isEmpty, "the sent pills leave the draft")

        let inbox = center.tuneSession(folderID: 7, deviceID: Self.phone)
        XCTAssertFalse(inbox.composer.filesNeedText)
        XCTAssertNil(inbox.composer.shellFileHooks, "the Inbox Tune sheet stages no files, so blank text never sends")
    }

    /// A tower from before #3014 refuses a blank `tune_turn` (`invalid_params`, its own sentence): the refusal shows
    /// under the field, and the message stays — the pills (uploaded, so a resend reuses them) and an empty field.
    func testOldTowerRefusalOfFilesWithoutTextShowsOnTheMessage() async throws {
        let center = center()
        let made = try await openedWatchman(center)
        let send = try await sendWithAFile(center, made, "")
        refuse(center, try turnIndex(), .invalidParams, Self.oldTowerLine)
        let sent = try await finished(send)
        XCTAssertFalse(sent)
        XCTAssertEqual(made.composer.line, Self.oldTowerLine)
        XCTAssertEqual(made.composer.draft, "")
        let pills = center.drafts.draft(Self.chat).attachments
        XCTAssertEqual(pills.map(\.name), ["notes.md"], "the pills stay")
        XCTAssertEqual(pills.first?.state, .uploaded(501))
        XCTAssertTrue(made.composer.canSend, "Send is offered again")
    }

    /// Killed after a files-only turn left, and the older tower refused it meanwhile: the next launch gives the files
    /// back to the chat's draft with the tower's sentence, nothing is lost.
    func testOldTowerRefusalAfterARelaunchGivesTheFilesBack() async throws {
        let copy = try ChatOfflineCopy(path: nil)
        let sleeper: TickSleeper = sleeper
        let uploads = ChatUploads { [weak self] payload, _ in self?.uploaded.append(payload) }
        let first = ChatsCenter(sender: recorder.sender, uploads: uploads, copy: copy, now: { ChatFixture.now },
                                sleep: { try await sleeper.sleep($0) })
        let made = try await openedWatchman(first)
        let send = try await sendWithAFile(first, made, "")
        try await pollBounded({ (try? copy.outgoing().sends.first?.turnActionID) != nil }, "kept")
        let kept = try XCTUnwrap(try copy.outgoing().sends.first)
        XCTAssertEqual(kept.text, "")
        XCTAssertEqual(kept.files.map(\.attachmentID), [501])
        let turn = try XCTUnwrap(kept.turnActionID)

        // Killed. The next launch hears the refusal.
        let second = ChatsCenter(sender: RecordingChatSender().sender, copy: copy, now: { ChatFixture.now },
                                 sleep: { try await sleeper.sleep($0) })
        var refused = ChatsSnapshot()
        refused.failures = [turn: ChatActionFailure(reason: .invalidParams, message: Self.oldTowerLine)]
        second.apply(refused)
        let draft = second.drafts.draft(Self.chat)
        XCTAssertEqual(draft.text, "")
        XCTAssertEqual(draft.notice, Self.oldTowerLine)
        XCTAssertEqual(draft.attachments.map(\.name), ["notes.md"])
        XCTAssertEqual(draft.attachments.first?.state, .uploaded(501))
        XCTAssertTrue(try copy.outgoing().sends.isEmpty, "the refused send is no longer kept")

        // The killed run's own send ends too.
        first.apply(refused)
        _ = try await finished(send)
    }

    /// The sentence a tower from before #3014 refuses a blank turn with (`chatTurnInvalidMessage`).
    private static let oldTowerLine = "Your Mac can't send this message as it is"

    func testRefusedTurnKeepsDraftAndPills() async throws {
        let center = center()
        let made = try await openedWatchman(center)
        let send = try await sendWithAFile(center, made, "Read this")
        refuse(center, try turnIndex(), .writeFailed, "Your Mac couldn't start this reply")
        let sent = try await finished(send)
        XCTAssertFalse(sent)
        XCTAssertEqual(made.composer.draft, "Read this")
        XCTAssertEqual(made.composer.line, "Your Mac couldn't start this reply")
        let pills = center.drafts.draft(Self.chat).attachments
        XCTAssertEqual(pills.map(\.name), ["notes.md"], "the pills stay")
        XCTAssertEqual(pills.first?.state, .uploaded(501), "a resend reuses the uploaded file")
    }

    /// A file the provider cannot take is refused before the turn (`attachment_unsupported`): a definitive refusal,
    /// never "unreachable", so the text and the pills come back instead of the send being retried.
    func testUnsupportedFileRefusalKeepsDraftAndPills() async throws {
        let center = center()
        let made = try await openedWatchman(center)
        let send = try await sendWithAFile(center, made, "Read this")
        refuse(center, try turnIndex(), .attachmentUnsupported, "PDFs need a provider that reads them")
        let sent = try await finished(send)
        XCTAssertFalse(sent)
        XCTAssertEqual(made.composer.draft, "Read this")
        XCTAssertEqual(made.composer.line, "PDFs need a provider that reads them")
        XCTAssertEqual(center.drafts.draft(Self.chat).attachments.map(\.name), ["notes.md"], "the pills stay")
    }

    /// The same refusal of a queued message answers a definitive code, so the queue gives the message back.
    func testUnsupportedFileRefusalOfAQueuedMessageIsDefinitive() async throws {
        let center = center()
        let made = try await openedWatchman(center)
        XCTAssertNil(center.attach(data: Data("notes".utf8), fileName: "notes.md", conversation: Self.chat))
        let frozen = try XCTUnwrap(center.drafts.freezeStagedFiles(conversation: Self.chat))
        let request = ChatTurnRequest(
            conversationID: Self.chat, mode: .send, text: "Read this", clientKey: "queued-2",
            draft: ChatTurnDraft(text: "Read this", frozenFilesKey: frozen.key, queued: true))
        let answer = Task { try await made.client.send(.turn(request)) }
        try await pollBounded({ self.uploaded.count == 1 }, "the frozen file uploads")
        var echo = try XCTUnwrap(uploaded.first)
        echo.status = .applied
        echo.attachmentID = 503
        center.sending.receiveUpload(echo)
        try await pollBounded({ (try? self.recorder.params(TuneTurnParams.self).count) == 1 }, "tune_turn sent")
        refuse(center, try turnIndex(), .attachmentUnsupported, "PDFs need a provider that reads them")
        let echoed = try await answer.value
        XCTAssertEqual(echoed, .refused(code: "invalid", message: "PDFs need a provider that reads them"))
    }

    /// `ChatUI`'s own attach (`.attach(.sealedUpload)`) goes through the coordinator's sealed upload, the main chat's.
    func testSealedUploadAttachesThroughTheRelay() async throws {
        let center = center()
        let made = try await openedWatchman(center)
        let upload = ChatSealedUpload(uploadID: "u-1", name: "a.txt", mime: "text/plain", size: 1, file: try sealedFile())
        let answer = Task { try await made.client.send(.attach(conversationID: Self.chat, source: .sealedUpload(upload))) }
        try await pollBounded({ self.uploaded.count == 1 }, "upload sent")
        XCTAssertEqual(uploaded.first?.uploadID, "u-1")
        XCTAssertEqual(uploaded.first?.conversationID, Self.chat)
        var echo = try XCTUnwrap(uploaded.first)
        echo.status = .applied
        echo.attachmentID = 77
        center.sending.receiveUpload(echo)
        let echoed = try await answer.value
        XCTAssertEqual(echoed, .applied(.attachment(id: 77)))
    }
}

/// A one-byte file in its own temp folder: a sealed upload's file, which the attach removes with its folder.
private func sealedFile() throws -> URL {
    let dir = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString, isDirectory: true)
    try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
    let file = dir.appendingPathComponent("a.txt")
    try Data("a".utf8).write(to: file)
    return file
}

/// The Tune chat pane: only the Watchman chat's takes files.
@MainActor
final class TuneChatPaneTests: XCTestCase {
    func testInboxTuneTakesNoFiles() async throws {
        let recorder = RecordingChatSender()
        let sleeper = TickSleeper()
        defer { sleeper.cancelAll() }
        var uploaded = 0
        let center = ChatFixture.center(recorder, sleeper: sleeper, uploads: ChatUploads { _, _ in uploaded += 1 })
        let session = center.tuneSession(folderID: 7, deviceID: "phone-1")
        let pane = TuneChatPane(session: session, chats: center, inbox: InboxCenter(transport: FakeInboxHub().transport), shot: nil)
        XCTAssertFalse(pane.takesFiles, "the Inbox Tune sheet draws no paperclip")
        XCTAssertNil(session.composer.shellFileHooks, "nor freezes pills with a queued message")
        let upload = ChatSealedUpload(uploadID: "u", name: "a.txt", mime: "text/plain", size: 1, file: try sealedFile())
        let answer = try await session.client.send(.attach(conversationID: 3, source: .sealedUpload(upload)))
        guard case let .refused(code, _) = answer else { return XCTFail("an Inbox Tune attach is refused: \(answer)") }
        XCTAssertEqual(code, "unsupported")
        XCTAssertEqual(uploaded, 0, "nothing is uploaded")

        let watchman = center.watchmanChat(sessionID: 412, targetID: 318, deviceID: "phone-1")
        XCTAssertNotNil(watchman.composer.shellFileHooks, "the Watchman chat's composer freezes its pills")
    }
}

@MainActor
private final class SentBox {
    var done = false
    var sent = false
}
