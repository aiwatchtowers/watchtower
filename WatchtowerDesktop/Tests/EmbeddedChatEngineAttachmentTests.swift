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
        let spec = WatchmanChatSurface.spec(target: 1, conversationID: conversationID, tools: false) {}
        let engine = EmbeddedChatEngine(spec: spec,
                                        store: DatabaseEmbeddedChatStore(dbPool: pool, conversationID: conversationID),
                                        aiService: ai, gate: EmbeddedStreamGate(limit: 3))
        engine.attachmentTray = tray
        return engine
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

    /// Only the Watchman chat takes files: every other embedded chat gets no tray, so its composer draws no paperclip.
    func testASurfaceWithoutAttachmentsHasNoPaperclip() throws {
        let factory = EmbeddedChatEngineFactory()
        factory.chatWrites = .fake(pool)
        factory.dbPool = pool
        factory.chatClient = { [client] in client }
        let watchman = factory.center.engine(
            for: WatchmanChatSurface.spec(target: 1, conversationID: conversationID, tools: false) {})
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
