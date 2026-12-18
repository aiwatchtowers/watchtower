import Foundation
@testable import WatchtowerCore
@testable import WatchtowerDesktop
import XCTest

/// The done notice's state after the one-time encryption (db encryption
/// spec §6.5, §9, O11 (a)): kept across launches in a suite-scoped defaults
/// until Prepare to move… or ✕, the plaintext backups' list and delete over
/// a fake `db plaintext-copies` answering Go's goldens. Nothing spawns a
/// process; nothing reads this Mac's sidecar or defaults.
@MainActor
final class EncryptionDoneCenterTests: XCTestCase {
    private var suiteName = ""
    private var defaults = UserDefaults.standard
    private let logs = LaunchLog()

    override func setUp() async throws {
        suiteName = "EncryptionDoneCenterTests.\(UUID().uuidString)"
        defaults = try XCTUnwrap(UserDefaults(suiteName: suiteName))
        logs.clear()
    }

    override func tearDown() async throws {
        defaults.removePersistentDomain(forName: suiteName)
    }

    private static let copies = [
        PlaintextCopy(name: "watchtower.db.bak-20260101", bytes: 600_064),
        PlaintextCopy(name: "watchtower.db.old", bytes: 4_096)
    ]

    private static func sidecar(_ keyID: String) -> DatabaseKeySidecar {
        DatabaseKeySidecar(format: 1, keyID: keyID, kind: .mac, createdAt: "2026-12-14T10:00:00Z", restoredAt: nil)
    }

    private func makeCenter(_ cli: FakeCopiesCLI, sidecarKey: String? = "k1") -> EncryptionDoneCenter {
        let center = EncryptionDoneCenter(defaults: defaults, cli: cli) { [logs] in logs.append($0) }
        center.readSidecar = { sidecarKey.map(Self.sidecar) }
        return center
    }

    // MARK: - Kept across launches

    func testPersistsAcrossANewCenter() async throws {
        let first = makeCenter(FakeCopiesCLI())
        first.record(EncryptionDone(keyID: "k1", copies: Self.copies))
        XCTAssertNotNil(first.notice?.copiesLine)
        XCTAssertEqual(defaults.string(forKey: EncryptionDoneCenter.keyIDDefaultsKey), "k1")

        // A relaunch: a new center over the same defaults lists the copies
        // again with the CLI.
        let cli = FakeCopiesCLI(lists: [.success(Self.copies)])
        let relaunched = makeCenter(cli)
        await relaunched.refreshCopies()
        let notice = try XCTUnwrap(relaunched.notice)
        XCTAssertEqual(notice.text, DatabaseEncryptionCopy.doneText)
        XCTAssertEqual(notice.copiesLine, DatabaseEncryptionCopy.copiesLine(names: Self.copies.map(\.name)))
        XCTAssertEqual(cli.listCalls, 1)
    }

    /// A relaunch whose list fails (not found, the 60 s timeout, a crash or a
    /// non-zero exit with no answer line, or a refusal line carrying the
    /// CLI's `message`): the notice shows the fixed sentence, the details,
    /// the CLI's message included, only in the log (ask #1303). A list that then succeeds, even with no copies,
    /// drops it; an empty list says nothing.
    func testListThatDoesNotRunShowsTheFixedSentenceAndLogsTheDetails() async throws {
        let cases: [(String, any Error, String)] = [
            ("not found", ProcessEncryptionCLI.Failure.cliNotFound, "the watchtower CLI was not found"),
            ("timeout", ProcessEncryptionCLI.Failure.copiesFailed("db plaintext-copies timed out after 60 s"),
             "timed out after 60 s"),
            ("crash", ProcessEncryptionCLI.Failure.copiesFailed("db plaintext-copies exited 2: boom"), "exited 2: boom"),
            // `listCopies` turns a refusal line's `message` into this error.
            ("refusal with a message",
             ProcessEncryptionCLI.Failure.copiesFailed("read the workspace folder: permission denied"),
             "permission denied")
        ]
        for (name, error, detail) in cases {
            logs.clear()
            defaults.set("k1", forKey: EncryptionDoneCenter.keyIDDefaultsKey)
            let cli = FakeCopiesCLI(lists: [.failure(error), .success([])])
            let center = makeCenter(cli)
            await center.refreshCopies()

            let notice = try XCTUnwrap(center.notice, name)
            XCTAssertEqual(
                notice.listError, "Watchtower couldn't run the database command. The details are in the log.", name
            )
            XCTAssertNil(notice.copiesLine, name)
            XCTAssertNil(notice.deleteError, name)
            XCTAssertFalse([notice.text, notice.listError ?? ""].contains { $0.contains(detail) }, name)
            XCTAssertTrue(logs.items.contains { $0.contains(detail) }, "\(name): \(logs.items)")

            await center.refreshCopies()
            XCTAssertNil(center.notice?.listError, "\(name): an empty list says nothing")
            XCTAssertNil(center.notice?.copiesLine, name)
        }
    }

    /// No stored key, no CLI: an ordinary launch spawns nothing.
    func testRefreshWithNoStoredKeyRunsNothing() async {
        let cli = FakeCopiesCLI(lists: [.success(Self.copies)])
        let center = makeCenter(cli)
        await center.refreshCopies()
        XCTAssertNil(center.notice)
        XCTAssertEqual(cli.listCalls, 0)
    }

    /// A key replaced since (the sidecar names another) hides the notice.
    func testHiddenWhenTheSidecarNamesAnotherKey() async {
        let cli = FakeCopiesCLI()
        let center = makeCenter(cli, sidecarKey: "k2")
        center.record(EncryptionDone(keyID: "k1", copies: Self.copies))
        await center.refreshCopies()
        XCTAssertNil(center.notice)
        XCTAssertEqual(cli.listCalls, 0)
    }

    /// A stored value of the wrong type reads as no key.
    func testWrongTypeReadsAsNil() {
        defaults.set(42, forKey: EncryptionDoneCenter.keyIDDefaultsKey)
        XCTAssertNil(makeCenter(FakeCopiesCLI()).notice)
    }

    // MARK: - Prepare and ✕

    func testPrepareRoutesToSystemWithThePrepareFlagAndClears() async {
        let appState = AppState.isolated(encryptionDoneCLI: FakeCopiesCLI())
        let center = appState.encryptionDone
        center.readSidecar = { Self.sidecar("k1") }
        center.record(EncryptionDone(keyID: "k1", copies: []))
        XCTAssertNotNil(center.notice)

        center.prepare()

        XCTAssertEqual(appState.settingsTab, .system)
        XCTAssertTrue(appState.databaseSettingsPrepareRequested)
        XCTAssertNil(center.notice)
        XCTAssertNil(AppState.isolatedDefaults.object(forKey: EncryptionDoneCenter.keyIDDefaultsKey))
    }

    func testDismissClears() {
        let center = makeCenter(FakeCopiesCLI())
        center.record(EncryptionDone(keyID: "k1", copies: Self.copies))
        center.dismiss()
        XCTAssertNil(center.notice)
        XCTAssertNil(defaults.object(forKey: EncryptionDoneCenter.keyIDDefaultsKey))
        XCTAssertNil(makeCenter(FakeCopiesCLI()).notice, "a relaunch shows nothing")
    }

    // MARK: - Delete

    func testDeleteSuccessRemovesTheLineAndKeepsTheNotice() async throws {
        let cli = FakeCopiesCLI(deletes: [.success(try Self.answer("deleted.json"))], lists: [.success([])])
        let center = makeCenter(cli)
        center.record(EncryptionDone(keyID: "k1", copies: Self.copies))

        center.deleteCopies()
        XCTAssertTrue(center.isDeleting)
        await center.running?.value

        XCTAssertEqual(cli.deleted, [Self.copies.map(\.name)])
        let notice = try XCTUnwrap(center.notice, "the rest of the notice stays")
        XCTAssertNil(notice.copiesLine)
        XCTAssertNil(notice.deleteButton)
        XCTAssertNil(notice.deleteError)
        XCTAssertFalse(center.isDeleting)
        XCTAssertEqual(cli.listCalls, 1, "the copies are listed again")
    }

    /// `not_a_copy` and `refused_under_agent` keep the line with the CLI's
    /// sentence under it; nothing is listed again.
    func testDeleteRefusedKeepsTheLineWithTheSentence() async throws {
        for golden in ["not_a_copy.json", "refused_under_agent.json", "failed.json"] {
            let answer = try Self.answer(golden)
            let cli = FakeCopiesCLI(deletes: [.success(answer)])
            let center = makeCenter(cli)
            center.record(EncryptionDone(keyID: "k1", copies: Self.copies))

            center.deleteCopies()
            await center.running?.value

            let notice = try XCTUnwrap(center.notice, golden)
            XCTAssertNotNil(notice.copiesLine, golden)
            XCTAssertNotNil(notice.deleteButton, golden)
            XCTAssertEqual(notice.deleteError, answer.message, golden)
            XCTAssertEqual(cli.listCalls, 0, golden)
        }
    }

    /// No sentence from the CLI (not found, a 60 s timeout, a crash or a
    /// non-zero exit with no answer line, a refusal with no `message`): one
    /// fixed sentence under the line, the details in the log only, the line
    /// and its button kept (ask #1303).
    func testDeleteWithNoCLISentenceShowsTheFixedSentenceAndLogsTheDetails() async throws {
        let refusal = try JSONDecoder().decode(
            PlaintextCopiesDeleteAnswer.self, from: Data(#"{"ok":false,"error":"failed"}"#.utf8)
        )
        let cases: [(String, Result<PlaintextCopiesDeleteAnswer, any Error>, String)] = [
            ("not found", .failure(ProcessEncryptionCLI.Failure.cliNotFound), "the watchtower CLI was not found"),
            ("timeout", .failure(ProcessEncryptionCLI.Failure.copiesFailed("db plaintext-copies timed out after 60 s")),
             "timed out after 60 s"),
            ("crash", .failure(ProcessEncryptionCLI.Failure.copiesFailed("db plaintext-copies exited 2: boom")),
             "exited 2: boom"),
            ("refusal with no message", .success(refusal), "failed")
        ]
        for (name, reply, detail) in cases {
            logs.clear()
            let center = makeCenter(FakeCopiesCLI(deletes: [reply]))
            center.record(EncryptionDone(keyID: "k1", copies: Self.copies))
            center.deleteCopies()
            await center.running?.value

            let notice = try XCTUnwrap(center.notice, name)
            XCTAssertEqual(
                notice.deleteError, "Watchtower couldn't run the database command. The details are in the log.", name
            )
            XCTAssertNotNil(notice.copiesLine, name)
            XCTAssertNotNil(notice.deleteButton, name)
            XCTAssertFalse(notice.text.contains(detail) || (notice.copiesLine ?? "").contains(detail), name)
            XCTAssertTrue(logs.items.contains { $0.contains(detail) }, "\(name): \(logs.items)")
        }
    }

    /// A delete whose follow-up list fails leaves copies and the list's
    /// sentence; a new delete drops that sentence when it starts, so a
    /// second failure shows the fixed sentence once, not twice (ask #1303).
    func testNewDeleteClearsTheListSentence() async throws {
        let partial = try JSONDecoder().decode(
            PlaintextCopiesDeleteAnswer.self, from: Data(#"{"ok":true,"deleted":["watchtower.db.bak-20260101"]}"#.utf8)
        )
        let refusal = try JSONDecoder().decode(
            PlaintextCopiesDeleteAnswer.self, from: Data(#"{"ok":false,"error":"failed"}"#.utf8)
        )
        let cli = FakeCopiesCLI(
            deletes: [.success(partial), .success(refusal)],
            lists: [.failure(ProcessEncryptionCLI.Failure.cliNotFound)]
        )
        let center = makeCenter(cli)
        center.record(EncryptionDone(keyID: "k1", copies: Self.copies))

        center.deleteCopies()
        await center.running?.value
        let afterList = try XCTUnwrap(center.notice)
        XCTAssertEqual(afterList.copiesLine, DatabaseEncryptionCopy.copiesLine(names: ["watchtower.db.old"]))
        XCTAssertEqual(afterList.listError, DatabaseEncryptionCopy.commandFailedLine)

        center.deleteCopies()
        XCTAssertNil(center.notice?.listError, "a new delete drops the list's sentence")
        await center.running?.value
        let notice = try XCTUnwrap(center.notice)
        XCTAssertNil(notice.listError)
        XCTAssertEqual(notice.deleteError, DatabaseEncryptionCopy.commandFailedLine)
        XCTAssertNotNil(notice.copiesLine)
    }

    /// A second Delete while one runs starts nothing.
    func testDeleteRunsOnceAtATime() async throws {
        let gate = DeleteGate()
        let cli = FakeCopiesCLI(deletes: [.success(try Self.answer("deleted.json"))], lists: [.success([])], gate: gate)
        let center = makeCenter(cli)
        center.record(EncryptionDone(keyID: "k1", copies: Self.copies))
        center.deleteCopies()
        await gate.waitUntilEntered()
        center.deleteCopies()
        gate.release()
        await center.running?.value
        XCTAssertEqual(cli.deleted.count, 1)
    }

    /// The notice closes while the delete runs: the delete finishes, its
    /// outcome is logged, and nothing comes back.
    func testDeleteStillRunningWhenDismissedFinishesAndIsLogged() async throws {
        let gate = DeleteGate()
        let cli = FakeCopiesCLI(deletes: [.success(try Self.answer("deleted.json"))], lists: [.success([])], gate: gate)
        let center = makeCenter(cli)
        center.record(EncryptionDone(keyID: "k1", copies: Self.copies))
        center.deleteCopies()
        let running = try XCTUnwrap(center.running)
        await gate.waitUntilEntered()

        center.dismiss()
        XCTAssertNil(center.notice)
        gate.release()
        await running.value

        XCTAssertEqual(cli.deleted, [Self.copies.map(\.name)])
        XCTAssertTrue(logs.items.contains { $0.contains("deleted") && $0.contains("watchtower.db.old") }, "\(logs.items)")
        XCTAssertNil(center.notice)
        XCTAssertEqual(cli.listCalls, 0, "nothing to show the copies on")
        XCTAssertFalse(center.isDeleting)
    }

    // MARK: - Helpers

    nonisolated private static let goldens = URL(fileURLWithPath: #filePath)
        .deletingLastPathComponent()   // Tests
        .deletingLastPathComponent()   // WatchtowerDesktop
        .deletingLastPathComponent()   // repo root
        .appendingPathComponent("cmd/testdata/plaintext_copies_answers")

    nonisolated private static func answer(_ name: String) throws -> PlaintextCopiesDeleteAnswer {
        try JSONDecoder().decode(
            PlaintextCopiesDeleteAnswer.self, from: Data(contentsOf: goldens.appendingPathComponent(name))
        )
    }
}

/// Holds a fake delete until the test releases it.
final class DeleteGate: @unchecked Sendable {
    private let lock = NSLock()
    private var entered = false
    private var enteredWaiters: [CheckedContinuation<Void, Never>] = []
    private var released = false
    private var releaseWaiters: [CheckedContinuation<Void, Never>] = []

    func enterAndWait() async {
        let waiters = lock.withLock {
            entered = true
            defer { enteredWaiters = [] }
            return enteredWaiters
        }
        waiters.forEach { $0.resume() }
        await withCheckedContinuation { continuation in
            let now = lock.withLock {
                if released { return true }
                releaseWaiters.append(continuation)
                return false
            }
            if now { continuation.resume() }
        }
    }

    func waitUntilEntered() async {
        await withCheckedContinuation { continuation in
            let now = lock.withLock {
                if entered { return true }
                enteredWaiters.append(continuation)
                return false
            }
            if now { continuation.resume() }
        }
    }

    func release() {
        let waiters = lock.withLock {
            released = true
            defer { releaseWaiters = [] }
            return releaseWaiters
        }
        waiters.forEach { $0.resume() }
    }
}

/// `db plaintext-copies` answering scripted results in order.
final class FakeCopiesCLI: PlaintextCopiesCLI, @unchecked Sendable {
    struct Unscripted: Error {}

    private let lock = NSLock()
    private var deletes: [Result<PlaintextCopiesDeleteAnswer, any Error>]
    private var lists: [Result<[PlaintextCopy], any Error>]
    private let gate: DeleteGate?
    private(set) var deleted: [[String]] = []
    private(set) var listCalls = 0

    init(
        deletes: [Result<PlaintextCopiesDeleteAnswer, any Error>] = [],
        lists: [Result<[PlaintextCopy], any Error>] = [],
        gate: DeleteGate? = nil
    ) {
        self.deletes = deletes
        self.lists = lists
        self.gate = gate
    }

    func listCopies() async throws -> [PlaintextCopy] {
        let next = lock.withLock {
            listCalls += 1
            return lists.isEmpty ? nil : lists.removeFirst()
        }
        guard let next else { throw Unscripted() }
        return try next.get()
    }

    func deleteCopies(_ names: [String]) async throws -> PlaintextCopiesDeleteAnswer {
        let next = lock.withLock {
            deleted.append(names)
            return deletes.isEmpty ? nil : deletes.removeFirst()
        }
        await gate?.enterAndWait()
        guard let next else { throw Unscripted() }
        return try next.get()
    }
}
