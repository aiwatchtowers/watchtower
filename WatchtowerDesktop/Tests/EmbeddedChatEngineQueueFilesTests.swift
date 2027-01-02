import ChatUI
import ChatWire
import GRDB
import WatchtowerCore
@testable import WatchtowerDesktop
import WatchtowerTestSupport
import XCTest

/// A waiting message's files in the app's own tray (`ChatAttachmentTray`): out of the composer, still attached, and
/// back, sent or discarded with their message.
@MainActor
final class EmbeddedChatEngineQueueFilesTests: XCTestCase {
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

    /// Turn "one" streams and "two" waits with file 31.
    private func queuedWithAFile() async throws -> EmbeddedChatEngine {
        let engine = EmbeddedChatEngine(spec: WatchmanChatSurface.spec(target: 1, conversationID: conversationID),
                                        store: DatabaseEmbeddedChatStore(dbPool: pool, conversationID: conversationID),
                                        aiService: ai, gate: EmbeddedStreamGate(limit: 3))
        engine.attachmentTray = tray
        XCTAssertTrue(engine.send("one"))
        await engine.started()
        await tray.attach(.path("/tmp/acme-plan.png"))
        engine.draft = "two"
        XCTAssertTrue(engine.sendDraft())
        _ = try XCTUnwrap(engine.waiting.first)
        XCTAssertEqual(tray.attachments.map(\.id), [], "the file left the composer with its message")
        XCTAssertEqual(discards, [])
        return engine
    }

    private var discards: [Int64] {
        client.ops.compactMap { if case let .attachDiscard(_, id) = $0 { id } else { nil } }
    }

    private func completeReply() {
        ai.emit(.text("ok"), .turnComplete("ok"), .done)
        ai.finish()
    }

    func testAStartedQueuedTurnTakesItsFile() async throws {
        let engine = try await queuedWithAFile()
        await tray.attach(.path("/tmp/acme-notes.txt"))
        completeReply()
        await ai.untilCalls(2)
        await engine.started()
        XCTAssertEqual(ai.calls.last?.persist?.attachmentIDs, [31])
        engine.stop()
        await engine.finished()
        XCTAssertEqual(tray.attachments.map(\.id), [32])
        XCTAssertEqual(discards, [])
    }

    func testStopBringsTheFileBackAhead() async throws {
        let engine = try await queuedWithAFile()
        await tray.attach(.path("/tmp/acme-notes.txt"))
        engine.stop()
        await engine.finished()
        XCTAssertEqual(tray.attachments.map(\.name), ["acme-plan.png", "acme-notes.txt"])
        XCTAssertEqual(engine.draft, "two")
    }

    func testRemoveDiscardsTheStoredFile() async throws {
        let engine = try await queuedWithAFile()
        engine.removeWaiting(id: engine.waiting.first?.id ?? UUID())
        await client.sent(1) { if case .attachDiscard = $0 { true } else { false } }
        XCTAssertEqual(discards, [31])
        XCTAssertEqual(engine.waiting, [])
        engine.stop()
        await engine.finished()
        XCTAssertEqual(tray.attachments, [])
    }

    /// The queued turn's file was swept meanwhile: the words come back, the file goes and the line says why.
    func testAnExpiredFileOfTheHeadIsDropped() async throws {
        let engine = try await queuedWithAFile()
        ai.persistStartSessionError = ChatSessionError(
            turnID: nil, code: .internalError, message: "A file of this message is no longer attached. Attach it again.",
            retryable: false, reason: EmbeddedChatErrorClassifier.attachmentMissingReason)
        completeReply()
        await client.sent(1) { if case .attachDiscard = $0 { true } else { false } }
        XCTAssertEqual(engine.draft, "two")
        XCTAssertEqual(tray.attachments, [])
        XCTAssertEqual(tray.notice, ChatAttachmentTray.expiredLine)
    }
}
