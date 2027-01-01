import GRDB
import XCTest
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerInterface
import WatchtowerTestSupport

/// How `DatabaseDraftMirror` writes: at most one write in flight and one waiting per key, a failed one again with the
/// next, a limit at the quit, and nothing the link cannot carry.
@MainActor
final class EmbeddedDraftMirrorWriteTests: XCTestCase {
    private var defaults: UserDefaults!
    private var suite = ""
    private var pool: DatabasePool!
    private var path = ""
    private var writes: ChatWrites!
    private var tower: FakeChatTower!
    /// A `chat.draft.save` while `holdSaves` is set waits here.
    private let held = HandOpenedSleeps()
    private let limit = HandOpenedSleeps()
    private let first = EmbeddedChatKey(contextType: "track", contextID: "1", conversationID: 10)
    private let second = EmbeddedChatKey(contextType: "track", contextID: "1", conversationID: 11)

    override func setUp() async throws {
        suite = "embedded-draft-mirror-write-tests-\(UUID().uuidString)"
        defaults = try XCTUnwrap(UserDefaults(suiteName: suite))
        (pool, path) = try TestDatabase.createPool()
        (writes, tower) = FakeChatTower.writes(pool)
    }

    override func tearDown() async throws {
        defaults.removePersistentDomain(forName: suite)
        pool = nil
        TestDatabase.cleanup(path: path)
    }

    private func makeMirror(open: Bool = true) -> DatabaseDraftMirror {
        let limit = self.limit
        let mirror = DatabaseDraftMirror(defaults: defaults) { await limit.sleep() }
        mirror.reader = pool
        if open { mirror.writes = writes }
        return mirror
    }

    private func holdSaves() {
        let held = self.held
        tower.beforeApply = { command in
            if command == .chatDraftSave { await held.sleep() }
        }
    }

    private func row(_ key: EmbeddedChatKey) throws -> String? {
        try pool.read { try QueuedDraftQueries.text($0, key: key.description) }
    }

    private func saved() -> [String?] { tower.calls(.chatDraftSave).map { $0["text"] as? String } }

    // MARK: - The quit

    func testAHeldWriteDoesNotHoldTheQuitBeyondTheLimit() async throws {
        let mirror = makeMirror(open: false)
        let factory = EmbeddedChatEngineFactory(draftMirror: mirror)
        factory.chatWrites = writes
        factory.dbPool = pool
        holdSaves()
        mirror.save("held", for: first)
        await held.untilCalled(1)
        let quit = Task { await factory.finishAllForQuit() }
        await limit.untilCalled(1)
        limit.open()
        await quit.value
        XCTAssertNil(try row(first), "the quit went on without it")
        held.open()
        await mirror.writesSettled()
        XCTAssertEqual(try row(first), "held")
    }

    func testTheQuitWritesAFailedTextOnceMore() async throws {
        let mirror = makeMirror()
        tower.refuse(.chatDraftSave, with: "busy")
        mirror.save("one", for: first)
        await mirror.writesSettled()
        XCTAssertEqual(saved(), ["one"], "no retry by itself")
        tower.refuse(.chatDraftSave, with: nil)
        // The limit stays closed: open, it could end the quit before the retry.
        await mirror.settleForQuit()
        XCTAssertEqual(saved(), ["one", "one"])
    }

    func testTheQuitTriesARefusedTextOnlyOnce() async throws {
        let mirror = makeMirror()
        tower.refuse(.chatDraftSave, with: "busy")
        mirror.save("one", for: first)
        await mirror.writesSettled()
        limit.open()
        await mirror.settleForQuit()
        await mirror.writesSettled()
        XCTAssertEqual(saved(), ["one", "one"])
    }

    // MARK: - The latest value

    func testManyChangesOfOneChatMakeTwoWritesAtMost() async throws {
        let mirror = makeMirror()
        holdSaves()
        mirror.save("0", for: first)
        await held.untilCalled(1)
        for number in 1...20 { mirror.save("\(number)", for: first) }
        held.open(21)
        await mirror.writesSettled()
        XCTAssertEqual(saved(), ["0", "20"])
        XCTAssertEqual(try row(first), "20")
    }

    func testAClearAfterAHeldSaveIsNotLost() async throws {
        let mirror = makeMirror()
        holdSaves()
        mirror.save("one", for: first)
        await held.untilCalled(1)
        mirror.save("two", for: first)
        mirror.clear(for: first)
        held.open(2)
        await mirror.writesSettled()
        XCTAssertNil(try row(first))
        XCTAssertEqual(saved(), ["one"], "the value the clear replaced is never sent")
    }

    // MARK: - A failed write

    func testAFailedClearGoesWithTheNextWrite() async throws {
        let mirror = makeMirror()
        mirror.save("sent", for: first)
        await mirror.writesSettled()
        tower.refuse(.chatDraftClear, with: "busy")
        mirror.clear(for: first)
        await mirror.writesSettled()
        XCTAssertEqual(try row(first), "sent")
        tower.refuse(.chatDraftClear, with: nil)
        mirror.save("other", for: second)
        await mirror.writesSettled()
        XCTAssertNil(try row(first), "a relaunch must not bring the sent text back")
        XCTAssertEqual(try row(second), "other")
    }

    func testAFailedSaveGoesWithTheNextWriteAsItIsThen() async throws {
        let mirror = makeMirror()
        tower.refuse(.chatDraftSave, with: "busy")
        mirror.save("old", for: first)
        await mirror.writesSettled()
        mirror.save("new", for: first)
        await mirror.writesSettled()
        tower.refuse(.chatDraftSave, with: nil)
        mirror.clear(for: second)
        await mirror.writesSettled()
        XCTAssertEqual(try row(first), "new")
    }

    /// A legacy default whose write failed stays, and goes once the retry lands.
    func testALegacyDraftGoesOnceItsRetryLands() async throws {
        let legacy = DatabaseDraftMirror.legacyPrefix + first.description
        defaults.set("from defaults", forKey: legacy)
        tower.refuse(.chatDraftSave, with: "busy")
        let mirror = makeMirror()
        await mirror.writesSettled()
        XCTAssertEqual(defaults.string(forKey: legacy), "from defaults")
        tower.refuse(.chatDraftSave, with: nil)
        mirror.clear(for: second)
        await mirror.writesSettled()
        XCTAssertEqual(try row(first), "from defaults")
        XCTAssertNil(defaults.string(forKey: legacy))
    }

    /// The old key's default goes with the write under the new key, and not before: a later launch would else write
    /// that text over a newer one.
    func testARekeyedLegacyDraftGoesOnceTheNewKeyIsWritten() async throws {
        let legacy = DatabaseDraftMirror.legacyPrefix + first.description
        defaults.set("from defaults", forKey: legacy)
        tower.refuse(.chatDraftSave, with: "busy")
        let mirror = makeMirror()
        await mirror.writesSettled()
        mirror.forget(first, movedTo: second)
        mirror.clear(for: second)
        mirror.save("from defaults", for: second)
        await mirror.writesSettled()
        XCTAssertEqual(defaults.string(forKey: legacy), "from defaults", "the only stored copy")
        tower.refuse(.chatDraftSave, with: nil)
        mirror.save("newer", for: second)
        await mirror.writesSettled()
        XCTAssertNil(defaults.string(forKey: legacy))

        let next = makeMirror()
        await next.writesSettled()
        XCTAssertNil(try row(first))
        XCTAssertEqual(try row(second), "newer")
    }

    /// After a re-key a late write under the old key would land on the new key's row (Go follows the conversation).
    func testAForgottenKeyIsNotWrittenAgain() async throws {
        let mirror = makeMirror()
        tower.refuse(.chatDraftSave, with: "busy")
        mirror.save("old", for: first)
        await mirror.writesSettled()
        tower.refuse(.chatDraftSave, with: nil)
        mirror.forget(first, movedTo: second)
        mirror.clear(for: second)
        mirror.save("moved", for: second)
        await mirror.writesSettled()
        XCTAssertEqual(saved(), ["old", "moved"])
        XCTAssertTrue(tower.calls(.chatDraftClear).isEmpty, "the row is replaced in one write, never gone between two")
        XCTAssertEqual(try row(second), "moved")
    }

    // MARK: - The frame limit

    func testATextTheLinkCannotCarryIsNotSent() async throws {
        let mirror = makeMirror()
        // Half the limit in bytes, over it once the quotes are escaped.
        mirror.save(String(repeating: "\"", count: EmbeddedDraftLimit.encodedBytes / 2 + 1), for: first)
        await mirror.writesSettled()
        XCTAssertEqual(tower.calls.count, 0)
        let fits = String(repeating: "a", count: EmbeddedDraftLimit.encodedBytes - 2)
        mirror.save(fits, for: first)
        await mirror.writesSettled()
        XCTAssertEqual(tower.calls.count, 1)
    }

    /// The largest text allowed still fits the hub's 1 MiB with its request around it.
    func testTheLimitLeavesRoomForTheRequest() throws {
        let text = String(repeating: "a", count: EmbeddedDraftLimit.encodedBytes - 2)
        let key = EmbeddedChatKey(contextType: "owner_ask_explain", contextID: String(repeating: "9", count: 500), conversationID: .max)
        let request = ChatDraftSaveRequest(requestID: UUID().uuidString, surfaceKey: key.description, text: text)
        XCTAssertLessThan(try JSONEncoder().encode(request).count, (1 << 20) - 1_024)
    }

    // MARK: - A deleted context

    func testClearContextClearsEveryConversationOfItOnly() async throws {
        let others = [
            EmbeddedChatKey(contextType: "track", contextID: "12", conversationID: 12),
            EmbeddedChatKey(contextType: "track", contextID: "1.2", conversationID: 13),
            EmbeddedChatKey(contextType: "tracks", contextID: "1", conversationID: 14)
        ]
        let before = makeMirror()
        for key in [first, second] + others { before.save("kept", for: key) }
        await before.writesSettled()

        let relaunched = makeMirror()
        relaunched.clearContext(type: "track", id: "1")
        await relaunched.writesSettled()
        XCTAssertNil(try row(first))
        XCTAssertNil(try row(second))
        for key in others { XCTAssertEqual(try row(key), "kept", key.description) }
        XCTAssertEqual(tower.calls(.chatDraftClear).count, 2)
    }
}
