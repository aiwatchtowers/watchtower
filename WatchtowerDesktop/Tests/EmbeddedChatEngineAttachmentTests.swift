import ChatUI
import ChatWire
import GRDB
import SwiftUI
import ViewInspector
import WatchtowerCore
@testable import WatchtowerDesktop
import WatchtowerTestSupport
import XCTest

/// Files in the Mac's Watchman goal chat (#3001 M1): the embedded engine sends the tray's ids as `--attachment`,
/// clears the tray only once `ai query` reports `started`, and on a refusal keeps the text (and the pills, unless the
/// files expired).
@MainActor
final class EmbeddedChatEngineAttachmentTests: XCTestCase {
    private var pool: DatabasePool!
    private var path: String!
    private var conversationID: Int64 = 0
    private var ai: ScriptedAIService!
    private var client: RecordingChatClient!
    private var tray: ChatAttachmentTray!

    override func setUpWithError() throws {
        (pool, path) = try TestDatabase.createPool()
        conversationID = try pool.write { db in
            try TestDatabase.insertChatConversation(db, contextType: WatchmanChatSurface.contextType)
        }
        ai = ScriptedAIService()
        client = RecordingChatClient()
        client.answer = { op in
            guard case let .attach(_, source: .path(path)) = op else { return nil }
            return .applied(.attachment(id: path.hasSuffix(".png") ? 31 : 32))
        }
        tray = ChatAttachmentTray(client: client, conversationID: conversationID)
    }

    override func tearDown() {
        TestDatabase.cleanup(path: path)
    }

    private func makeEngine() -> EmbeddedChatEngine {
        let spec = WatchmanChatSurface.spec(target: 1, conversationID: conversationID)
        let engine = EmbeddedChatEngine(spec: spec,
                                        store: DatabaseEmbeddedChatStore(dbPool: pool, conversationID: conversationID),
                                        aiService: ai, gate: EmbeddedStreamGate(limit: 3))
        engine.attachmentTray = tray
        return engine
    }

    /// The goal chat takes files and sends a message of files only (#3014 A5/B1); the console's twin of this
    /// test went with the console (#3058).
    func testGoalChatTakesFiles() {
        let spec = WatchmanChatSurface.spec(target: 1, conversationID: conversationID)
        XCTAssertTrue(spec.attachments)
        XCTAssertFalse(spec.filesNeedText)
    }

    private func attachTwo() async {
        await tray.attach(.path("/tmp/acme-plan.png"))
        await tray.attach(.path("/tmp/acme-notes.txt"))
        XCTAssertEqual(tray.attachments.map(\.id), [31, 32])
    }

    func testSendCarriesTheTrayIDs() async throws {
        let engine = makeEngine()
        await attachTwo()
        XCTAssertTrue(engine.send("look at these"))
        await engine.started()
        let persist = try XCTUnwrap(ai.calls.last?.persist)
        XCTAssertEqual(persist.attachmentIDs, [31, 32])
        let argv = WatchtowerAIService.persistArgs(persist)
        XCTAssertEqual(Array(argv.suffix(4)), ["--attachment", "31", "--attachment", "32"], "one flag per id")
        XCTAssertTrue(tray.attachments.isEmpty, "the owner message holds the files now")
        XCTAssertFalse(client.ops.contains { if case .attachDiscard = $0 { true } else { false } },
                       "a started turn's files are never discarded")
        ai.finish()
        await engine.finished()
    }

    func testTrayClearsOnlyWhenStarted() async throws {
        let engine = makeEngine()
        await attachTwo()
        ai.holdPersistStart()
        XCTAssertTrue(engine.send("look at these"))
        await ai.untilCalls(1)
        XCTAssertEqual(tray.attachments.map(\.id), [31, 32], "no `started` yet: the pills stay")
        ai.releasePersistStart()
        await engine.started()
        XCTAssertTrue(tray.attachments.isEmpty)
        ai.finish()
        await engine.finished()
    }

    /// A file of the draft was swept or discarded elsewhere: the text comes back, every pill goes and the line asks
    /// to attach them again.
    func testMissingFilesDropPillsKeepText() async throws {
        let engine = makeEngine()
        await attachTwo()
        ai.persistStartSessionError = ChatSessionError(
            turnID: nil, code: .internalError, message: "A file of this message is no longer attached. Attach it again.",
            retryable: false, reason: EmbeddedChatErrorClassifier.attachmentMissingReason)
        XCTAssertTrue(engine.send("look at these"))
        await engine.finished()
        XCTAssertEqual(engine.draft, "look at these")
        XCTAssertTrue(tray.attachments.isEmpty)
        XCTAssertEqual(tray.notice, ChatAttachmentTray.expiredLine)
        XCTAssertNil(engine.bannerError)
        XCTAssertEqual(EmbeddedChatComposer.status(of: engine), .error(ChatAttachmentTray.expiredLine))
        await client.sent(2) { if case .attachDiscard = $0 { true } else { false } }
    }

    /// Only the files the refused turn carried go: one attached while the send was on its way was not in it and stays.
    func testMissingFilesKeepAPillAttachedDuringTheSend() async throws {
        let engine = makeEngine()
        await tray.attach(.path("/tmp/acme-plan.png"))
        ai.holdPersistStart()
        ai.persistStartSessionError = ChatSessionError(
            turnID: nil, code: .internalError, message: "A file of this message is no longer attached. Attach it again.",
            retryable: false, reason: EmbeddedChatErrorClassifier.attachmentMissingReason)
        XCTAssertTrue(engine.send("look at this"))
        await ai.untilCalls(1)
        await tray.attach(.path("/tmp/acme-notes.txt"))
        ai.releasePersistStart()
        await engine.finished()
        XCTAssertEqual(tray.attachments.map(\.id), [32], "the pill attached during the send stays")
        XCTAssertEqual(tray.notice, ChatAttachmentTray.expiredLine)
        await client.sent(1) { if case .attachDiscard = $0 { true } else { false } }
        let discarded = client.ops.filter { if case .attachDiscard = $0 { true } else { false } }
        XCTAssertEqual(discarded, [.attachDiscard(conversationID: conversationID, attachmentID: 31)])
    }

    /// The tray's line (expired files, a refused file) goes with the next owner turn, even one with no files: it is
    /// never left on screen as an error over a chat that sends.
    func testATextOnlyTurnClearsTheTraysLine() async throws {
        let engine = makeEngine()
        await tray.attach(.path("/tmp/acme-plan.png"))
        tray.filesExpired([31])
        XCTAssertEqual(EmbeddedChatComposer.status(of: engine), .error(ChatAttachmentTray.expiredLine))
        XCTAssertTrue(engine.send("never mind the file"))
        await engine.started()
        XCTAssertEqual(ai.calls.last?.persist?.attachmentIDs, [])
        XCTAssertNil(tray.notice)
        ai.finish()
        await engine.finished()
        XCTAssertNil(EmbeddedChatComposer.status(of: engine))
    }

    /// A Watchman chat sends a message of files only (#3014 B1): Send goes with files and no text; a surface whose
    /// spec keeps `filesNeedText` still needs text beside the files, in the composer and in the engine.
    func testSendNeedsTextBesideTheFiles() async throws {
        func sendDisabled(_ engine: EmbeddedChatEngine) throws -> Bool {
            let view = EmbeddedChatComposer(engine: engine, placeholder: "Ask")
            let send = try view.inspect().find(ViewType.Button.self) { try $0.accessibilityLabel().string() == "Send" }
            return try send.isDisabled()
        }
        let watchman = makeEngine()
        XCTAssertTrue(try sendDisabled(watchman), "no files, no text")
        await attachTwo()
        XCTAssertFalse(try sendDisabled(watchman), "the Watchman chat: files without text")

        let base = WatchmanChatSurface.spec(target: 1, conversationID: conversationID)
        let needsText = EmbeddedChatEngine(
            spec: ChatSurfaceSpec(key: base.key, persistence: base.persistence, toolAccess: .draftOnly,
                                  ownerInstructions: false, systemPrompt: { "" }, historyInPrompt: false,
                                  compose: base.compose, emptyHint: "", attachments: true),
            store: DatabaseEmbeddedChatStore(dbPool: pool, conversationID: conversationID),
            aiService: ai, gate: EmbeddedStreamGate(limit: 3))
        needsText.attachmentTray = tray
        XCTAssertTrue(try sendDisabled(needsText), "files without text")
        XCTAssertFalse(needsText.send("  "), "the engine refuses it too")
        XCTAssertTrue(ai.calls.isEmpty)
        needsText.draft = "look at these"
        XCTAssertFalse(try sendDisabled(needsText), "files with text")
    }

    /// A message of files only goes as an owner turn with empty text and the files' ids on argv (CHAT-04: ids only).
    func testFilesWithoutTextAreSent() async throws {
        let engine = makeEngine()
        XCTAssertFalse(engine.send("   "), "no files, no text: nothing to send")
        await attachTwo()
        engine.draft = "  \n"
        XCTAssertTrue(engine.sendDraft())
        await engine.started()
        let persist = try XCTUnwrap(ai.calls.last?.persist)
        XCTAssertEqual(persist.ownerText, "")
        XCTAssertEqual(persist.attachmentIDs, [31, 32])
        let argv = WatchtowerAIService.persistArgs(persist)
        XCTAssertEqual(Array(argv.suffix(4)), ["--attachment", "31", "--attachment", "32"])
        XCTAssertTrue(tray.attachments.isEmpty, "the owner message holds the files now")
        XCTAssertEqual(engine.draft, "")
        ai.finish()
        await engine.finished()
    }

    /// A refused message of files only gives back no stray text: the draft stays as it was.
    func testRefusedFilesOnlySendLeavesTheDraftEmpty() async throws {
        let engine = makeEngine()
        await attachTwo()
        ai.persistStartSessionError = ChatSessionError(
            turnID: nil, code: .attachmentUnsupported, message: "This model can't see images.", retryable: false,
            reason: nil)
        XCTAssertTrue(engine.send(""))
        await engine.finished()
        XCTAssertEqual(engine.draft, "")
        XCTAssertEqual(tray.attachments.map(\.id), [31, 32])
    }

    /// A Retry of a message of files only still runs (spec A1): no owner row is written again and argv carries no new
    /// `--attachment` (the process copies the owner's text and files server side).
    func testRetryOfAFileOnlyTurnStillSends() async throws {
        let engine = makeEngine()
        await attachTwo()
        XCTAssertTrue(engine.send(""))
        await engine.finished()
        ai.finish(throwing: WatchtowerAIError.exitCode(1, "boom"))
        let idle = await waitForCondition { !engine.isStreaming }
        XCTAssertTrue(idle)
        XCTAssertTrue(engine.canRetry)
        let before = ai.calls.count
        engine.retry()
        await engine.started()
        XCTAssertEqual(ai.calls.count, before + 1, "the Retry runs")
        let persist = try XCTUnwrap(ai.calls.last?.persist)
        XCTAssertNil(persist.ownerText, "no owner row is written again")
        XCTAssertEqual(persist.attachmentIDs, [])
        XCTAssertFalse(WatchtowerAIService.persistArgs(persist).contains("--attachment"))
        ai.finish()
        await engine.finished()
    }

    /// A reopened chat: the stored owner message of files only is retried; one with no text and no files is not.
    func testStoredRetryOfAFileOnlyMessage() async throws {
        let conversationID = self.conversationID
        let owner = try await pool.write { db in
            let owner = try TestDatabase.insertChatMessage(db, conversationID: conversationID, role: "user", text: "",
                                                           turnID: "t1")
            // A reply with a turn id: one without is a Watchman note, never retried.
            _ = try TestDatabase.insertChatMessage(db, conversationID: conversationID, role: "assistant",
                                                   text: "", status: "error", turnID: "t1")
            return owner
        }
        let bare = makeEngine()
        bare.offerRetryOfStoredReply(hiddenPrompt: "")
        XCTAssertTrue(bare.canRetry)
        let before = ai.calls.count
        bare.retry()
        await bare.finished()
        XCTAssertEqual(ai.calls.count, before, "no text and no files: nothing to send")

        try await pool.write { db in
            try db.execute(sql: """
                INSERT INTO chat_attachments (conversation_id, message_id, name, mime, size, path, sha256, created_at)
                VALUES (?, ?, 'plan.png', 'image/png', 2048, 'f', 'x', 0)
                """, arguments: [conversationID, owner])
        }
        let engine = makeEngine()
        engine.offerRetryOfStoredReply(hiddenPrompt: "")
        engine.retry()
        await engine.started()
        XCTAssertEqual(ai.calls.count, before + 1, "the files are resent")
        let persist = try XCTUnwrap(ai.calls.last?.persist)
        XCTAssertNil(persist.ownerText)
        XCTAssertFalse(WatchtowerAIService.persistArgs(persist).contains("--attachment"))
        ai.finish()
        await engine.finished()
    }

    /// Any other refusal (a provider that cannot take the file): the text comes back and the pills stay.
    func testAnotherRefusalKeepsThePills() async throws {
        let engine = makeEngine()
        await attachTwo()
        ai.persistStartSessionError = ChatSessionError(
            turnID: nil, code: .attachmentUnsupported, message: "This model can't see images.", retryable: false,
            reason: nil)
        XCTAssertTrue(engine.send("look at these"))
        await engine.finished()
        XCTAssertEqual(engine.draft, "look at these")
        XCTAssertEqual(tray.attachments.map(\.id), [31, 32])
        XCTAssertNotNil(engine.bannerError)
    }

    /// A file still attaching holds the send (it would be missed).
    func testSendWaitsWhileAFileAttaches() async throws {
        let engine = makeEngine()
        let held = AsyncStream<Void>.makeStream()
        client.beforeAnswer = { op in
            guard case .attach = op else { return }
            for await _ in held.stream { break }
        }
        let attach = Task { await tray.attach(.path("/tmp/acme-plan.png")) }
        await client.sent(1) { if case .attach = $0 { true } else { false } }
        XCTAssertTrue(tray.isBusy)
        XCTAssertFalse(engine.send("look"), "Send waits for the file")
        held.continuation.yield()
        await attach.value
        XCTAssertTrue(engine.send("look"))
        await engine.started()
        XCTAssertEqual(ai.calls.last?.persist?.attachmentIDs, [31])
        ai.finish()
        await engine.finished()
    }

    /// Only the Watchman chats take files: every other embedded chat gets no tray, so its composer draws no paperclip.
    func testASurfaceWithoutAttachmentsHasNoPaperclip() throws {
        let factory = EmbeddedChatEngineFactory()
        factory.chatWrites = .fake(pool)
        factory.dbPool = pool
        factory.chatClient = { [client] in client }
        let watchman = factory.center.engine(
            for: WatchmanChatSurface.spec(target: 1, conversationID: conversationID))
        let other = factory.center.engine(for: ChatSurfaceSpec(
            key: EmbeddedChatKey(contextType: "idea", contextID: "1", conversationID: conversationID),
            persistence: .database(conversationID: conversationID), toolAccess: .draftOnly, ownerInstructions: false,
            systemPrompt: { "" }, emptyHint: ""))
        XCTAssertNotNil(watchman.chatAttachmentTray)
        XCTAssertNil(other.chatAttachmentTray)

        func paperclip(_ engine: EmbeddedChatEngine) throws -> Bool {
            let view = EmbeddedChatComposer(engine: engine, placeholder: "Ask")
            return (try? view.inspect().find(ViewType.Button.self) {
                try $0.accessibilityLabel().string() == "Attach files"
            }) != nil
        }
        XCTAssertTrue(try paperclip(watchman))
        XCTAssertFalse(try paperclip(other))
    }
}
