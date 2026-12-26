import Foundation
import SwiftUI
import ViewInspector
@testable import WatchtowerCore
@testable import WatchtowerDesktop
import WatchtowerTestSupport
import XCTest

/// The key screen's Restore Unencrypted Copy… (db encryption spec §6.3.1,
/// §6.5, R13) over a fake restore CLI answering Go's goldens: when it shows,
/// its confirm, and each answer's path. The launch's steps run against fake
/// CLIs; nothing spawns a process. `RestoreAnswer` decoding of every golden
/// is `DatabaseEncryptionAnswerDecodingTests` (Task 8), not repeated here.
@MainActor
final class DatabaseRestoreCenterTests: XCTestCase {
    private let calls = LaunchLog()
    private let sleeper = LaunchFakeSleeper()

    override func tearDown() async throws {
        sleeper.releaseAll()
    }

    // MARK: - When Restore shows

    /// Only in the swapped state, and only when the launch's check reported
    /// `restore_offered`: a transient key failure (no offer) and a pending
    /// sidecar (not swapped) show Try Again alone.
    func testRestoreShownOnlyWhenSwappedAndOffered() async throws {
        let cases: [(String, DatabaseKeyFailure, Bool)] = [
            ("check_swapped_restore_offered.json", .encryptionUnfinished(swapped: true), true),
            ("check_swapped_key_unavailable.json", .encryptionUnfinished(swapped: true), false),
            ("check_swapped_restore_offered.json", .encryptionUnfinished(swapped: false), false)
        ]
        for (check, failure, shown) in cases {
            let made = try makeAppState(checks: [check], opens: [.failure(failure)])
            await made.appState.openDatabaseAndStartDaemon()
            let actions = try XCTUnwrap(made.appState.databaseKeyScreenModel?.actions, check)
            XCTAssertEqual(actions.contains(.restoreUnencryptedCopy), shown, "\(check), \(failure)")
            XCTAssertFalse(actions.contains(.startFresh), "\(check), \(failure)")
        }
    }

    // MARK: - The confirm

    /// Restore asks first, with Cancel as the default; Cancel runs nothing.
    func testConfirmDefaultsToCancelAndCancelRunsNothing() async throws {
        XCTAssertEqual(DatabaseKeyScreenModel.restoreConfirm.defaultButton, .cancel)
        let made = try makeAppState(answers: [.answer("restored.json")])
        await made.appState.openDatabaseAndStartDaemon()
        let center = made.appState.databaseRestore

        center.askToRestore()
        XCTAssertTrue(center.isConfirming)
        center.cancelConfirm()
        XCTAssertEqual(center.phase, .idle)
        XCTAssertEqual(made.cli.restores, 0)
    }

    // MARK: - Answers

    /// Done: the launch's database steps run again, once; the check now says
    /// `restored`, so nothing is encrypted.
    func testSuccessRerunsLaunchDatabaseStepsOnce() async throws {
        let made = try makeAppState(
            checks: ["check_swapped_restore_offered.json", "check_restored.json"],
            opens: [.failure(DatabaseKeyFailure.encryptionUnfinished(swapped: true)), .failure(CocoaError(.fileNoSuchFile))],
            answers: [.answer("restored.json")]
        )
        await made.appState.openDatabaseAndStartDaemon()
        calls.clear()

        try await restore(made.appState)

        XCTAssertEqual(made.cli.restores, 1)
        XCTAssertEqual(calls.items, ["migrate", "encrypt check", "open"], "the steps once; no new encryption")
        XCTAssertNil(made.appState.databaseKeyFailure, "the reopen's own error takes its usual path")
        XCTAssertNil(made.appState.databaseRestore.errorLine)
        XCTAssertEqual(made.appState.databaseRestore.phase, .idle)
    }

    /// `key_works`: Try Again's path; the check no longer offers the restore,
    /// so the button is gone.
    func testKeyWorksRerunsLaunchStepsAndTheButtonGoes() async throws {
        for golden in ["restore_key_works.json", "restore_key_works_after_set_aside.json"] {
            calls.clear()
            let made = try makeAppState(
                checks: ["check_swapped_restore_offered.json", "check_swapped_key_unavailable.json"],
                opens: [.failure(DatabaseKeyFailure.encryptionUnfinished(swapped: true))],
                answers: [.answer(golden)]
            )
            await made.appState.openDatabaseAndStartDaemon()
            XCTAssertEqual(made.appState.databaseKeyScreenModel?.actions.contains(.restoreUnencryptedCopy), true)

            try await restore(made.appState)

            XCTAssertEqual(calls.items.filter { $0 == "open" }.count, 2, golden)
            XCTAssertEqual(made.appState.databaseKeyScreenModel?.actions, [.tryAgain, .reportProblem, .quit], golden)
            XCTAssertNil(made.appState.databaseRestore.errorLine, golden)
        }
    }

    /// Every other refusal, and a CLI that could not run, keeps the screen
    /// with the sentence under the buttons; nothing re-runs.
    func testRefusalsKeepTheScreenWithTheirSentence() async throws {
        let goldens = [
            "restore_key_unavailable.json", "restore_in_use.json", "restore_copy_damaged.json", "restore_busy.json",
            "restore_daemon_running.json", "restore_refused_under_agent.json", "restore_failed.json"
        ]
        for golden in goldens {
            calls.clear()
            let made = try makeAppState(answers: [.answer(golden)])
            await made.appState.openDatabaseAndStartDaemon()
            let failure = made.appState.databaseKeyFailure

            try await restore(made.appState)

            let answer = try JSONDecoder().decode(RestoreAnswer.self, from: Data(Self.goldenText(golden).utf8))
            XCTAssertEqual(made.appState.databaseRestore.errorLine, answer.message, golden)
            XCTAssertEqual(made.appState.databaseKeyFailure, failure, golden)
            XCTAssertEqual(calls.items.filter { $0 == "open" }.count, 1, "\(golden): nothing re-runs")
            XCTAssertEqual(made.appState.databaseKeyScreenModel?.actions.contains(.restoreUnencryptedCopy), true)
        }

        let failed = try makeAppState(answers: [.launchFailure])
        await failed.appState.openDatabaseAndStartDaemon()
        try await restore(failed.appState)
        XCTAssertEqual(failed.appState.databaseRestore.errorLine, DatabaseEncryptionCopy.commandFailedLine)
        XCTAssertNotNil(failed.appState.databaseKeyFailure)
    }

    /// A CLI that gives no sentence of its own (not found, a crash or a
    /// non-zero exit with no answer line, a refusal with no `message`) puts
    /// one fixed sentence under the buttons; the details go to the log and
    /// never on screen (ask #1303).
    func testNoCLISentenceShowsTheFixedSentenceAndLogsTheDetails() async throws {
        let cases: [(String, RestoreFakeCLI.Reply, String)] = [
            ("not found", .launchFailure, "the watchtower CLI was not found"),
            ("crash", .failure(ProcessEncryptionCLI.Failure.exited(2, detail: "panic: boom")), "db encrypt exited 2: panic: boom"),
            ("refusal with no message", .json(#"{"restored":false,"error":"busy"}"#), "busy")
        ]
        for (name, reply, detail) in cases {
            let logs = LaunchLog()
            let center = DatabaseRestoreCenter(cli: RestoreFakeCLI(replies: [reply])) { logs.append($0) }
            center.askToRestore()
            center.confirmRestore()
            await center.running?.value

            XCTAssertEqual(center.errorLine, "Watchtower couldn't run the database command. The details are in the log.", name)
            XCTAssertTrue(logs.items.contains { $0.contains(detail) }, "\(name): \(logs.items)")
            let view = DatabaseKeyView(
                model: DatabaseKeyScreenModel(failure: .encryptionUnfinished(swapped: true, restoreOffered: true)),
                isWorking: false, startFreshError: nil, restore: center
            ) { _ in }
            XCTAssertNoThrow(try view.inspect().find(text: DatabaseEncryptionCopy.commandFailedLine), name)
            XCTAssertThrowsError(try view.inspect().find(ViewType.Text.self) { try $0.string().contains(detail) }, name)
            XCTAssertEqual(center.phase, .idle, "\(name): the buttons come back")
        }
    }

    /// The copy_damaged sentence is spec §6.5's.
    func testCopyDamagedSentence() async throws {
        let made = try makeAppState(answers: [.answer("restore_copy_damaged.json")])
        await made.appState.openDatabaseAndStartDaemon()
        try await restore(made.appState)
        XCTAssertEqual(
            made.appState.databaseRestore.errorLine,
            "The unencrypted copy is damaged and can't be restored. Send a report with Report a Problem… so we can look into it."
        )
    }

    /// A restore still running when the screen is built again keeps its
    /// state: "Restoring…", every button off.
    func testRunningRestoreSurvivesReRender() async throws {
        let made = try makeAppState(answers: [.parked])
        await made.appState.openDatabaseAndStartDaemon()
        let center = made.appState.databaseRestore
        center.askToRestore()
        center.confirmRestore()
        await untilTurn { made.cli.restores == 1 }

        for _ in 0..<2 {
            let model = try XCTUnwrap(made.appState.databaseKeyScreenModel)
            let view = DatabaseKeyView(model: model, isWorking: false, startFreshError: nil, restore: center) { _ in }
            XCTAssertNoThrow(try view.inspect().find(text: "Restoring…"))
            XCTAssertTrue(try view.inspect().find(button: "Try Again").isDisabled())
            XCTAssertTrue(try view.inspect().find(button: "Restore Unencrypted Copy…").isDisabled())
            XCTAssertFalse(try view.inspect().find(button: "Quit").isDisabled(), "Quit ends the restore")
        }
        XCTAssertTrue(center.isRestoring)

        made.cli.release(.answer("restore_in_use.json"))
        await center.running?.value
        XCTAssertEqual(center.phase, .idle)
        XCTAssertNotNil(center.errorLine)
    }

    /// ⌘Q (or Quit) while restoring: the quit hook ends the restore's child
    /// before the daemon stop, the quit completes, and nothing reopens (the
    /// next launch resumes the restore from its marker).
    func testQuitWhileRestoringEndsTheChildAndReopensNothing() async throws {
        let made = try makeAppState(answers: [.parked])
        await made.appState.openDatabaseAndStartDaemon()
        let center = made.appState.databaseRestore
        center.askToRestore()
        center.confirmRestore()
        await untilTurn { made.cli.restores == 1 }
        calls.clear()

        var terminatedBeforeStop = false
        await TrayAppDelegate.stopDaemonForQuit(made.appState) { terminatedBeforeStop = made.cli.terminated }
        XCTAssertTrue(terminatedBeforeStop, "the restore's child goes before the daemon stop")
        await center.running?.value
        XCTAssertEqual(center.phase, .idle)
        XCTAssertFalse(calls.items.contains("open"), "nothing reopens after a quit")
        XCTAssertNil(center.errorLine)
    }

    /// Try Again drops the last refusal's sentence.
    func testTryAgainClearsTheSentence() async throws {
        let made = try makeAppState(answers: [.answer("restore_busy.json")])
        await made.appState.openDatabaseAndStartDaemon()
        try await restore(made.appState)
        XCTAssertNotNil(made.appState.databaseRestore.errorLine)

        await made.appState.retryDatabaseKeyOpen()
        XCTAssertNil(made.appState.databaseRestore.errorLine)
    }

    // MARK: - Helpers

    nonisolated private static let goldens = URL(fileURLWithPath: #filePath)
        .deletingLastPathComponent()   // Tests
        .deletingLastPathComponent()   // WatchtowerDesktop
        .deletingLastPathComponent()   // repo root
        .appendingPathComponent("cmd/testdata/db_encrypt_answers")

    nonisolated static func goldenText(_ name: String) throws -> String {
        try String(contentsOf: goldens.appendingPathComponent(name), encoding: .utf8)
    }

    /// Restore Unencrypted Copy…, Restore, then the whole restore.
    private func restore(_ appState: AppState) async throws {
        let center = appState.databaseRestore
        XCTAssertEqual(appState.databaseKeyScreenModel?.actions.contains(.restoreUnencryptedCopy), true)
        center.askToRestore()
        center.confirmRestore()
        XCTAssertTrue(center.isRestoring)
        await center.running?.value
    }

    private struct Made {
        let appState: AppState
        let cli: RestoreFakeCLI
    }

    /// A launch whose check (goldens, in order, the last repeats) finds the
    /// swapped state: its run fails on the key (exit 1), the opens follow
    /// `opens`, and the restore answers `answers`.
    private func makeAppState(
        checks: [String] = ["check_swapped_restore_offered.json"],
        opens: [Result<DatabaseManager, any Error>] = [.failure(DatabaseKeyFailure.encryptionUnfinished(swapped: true))],
        answers: [RestoreFakeCLI.Reply] = []
    ) throws -> Made {
        let calls = calls
        let sleeper = sleeper
        let decoded = try checks.map { try JSONDecoder().decode(EncryptionCheck.self, from: Data(Self.goldenText($0).utf8)) }
        let encrypt = EncryptFakeCLI(calls: calls, check: decoded[0], later: Array(decoded.dropFirst()))
        encrypt.exitsAtOnce = (1, try Self.goldenText("key_missing.json"))
        let script = KeyOpenScript(opens)
        let restoreCLI = RestoreFakeCLI(replies: answers)
        let appState = AppState.isolated(
            migrateDatabase: { calls.append("migrate") },
            openDatabase: {
                calls.append("open")
                return try script.open()
            },
            databaseEncryption: {
                DatabaseEncryptionStep(cli: encrypt, stopDaemon: {}, sleep: { _ in await sleeper.sleep() }, log: { _ in })
            },
            databaseRestoreCLI: restoreCLI
        )
        appState.daemonControlOverride = FakeDaemon()
        appState.onboarding.goTo(.complete)
        // Only the opens and the encryption check count; the run's own calls
        // are `DatabaseEncryptionLaunchTests`'.
        return Made(appState: appState, cli: restoreCLI)
    }
}

/// `db encrypt --restore-plaintext` answering goldens in order; `.parked`
/// waits until the test releases it.
final class RestoreFakeCLI: DatabaseRestoreCLI, @unchecked Sendable {
    enum Reply {
        case answer(String)
        case launchFailure
        /// The call throws this (a crash or an exit with no answer line).
        case failure(any Error)
        /// An answer line that is not a golden.
        case json(String)
        case parked
        /// A parked call cancelled (the quit): its child was terminated.
        case terminated
    }

    private let lock = NSLock()
    private var replies: [Reply]
    private var count = 0
    private var parked: CheckedContinuation<Reply, Never>?
    private var cancelled = false
    private var wasTerminated = false

    /// A parked call was cancelled: the real CLI SIGTERMs its child then.
    var terminated: Bool { lock.withLock { wasTerminated } }

    init(replies: [Reply]) {
        self.replies = replies
    }

    var restores: Int { lock.withLock { count } }

    func release(_ reply: Reply) {
        let waiter = lock.withLock { defer { parked = nil }; return parked }
        waiter?.resume(returning: reply)
    }

    func restorePlaintext() async throws -> RestoreAnswer {
        var reply = lock.withLock { replies.isEmpty ? Reply.launchFailure : replies.removeFirst() }
        if case .parked = reply {
            // Counted once parked, so a test that waits for the count can
            // release it.
            reply = await withTaskCancellationHandler {
                await withCheckedContinuation { continuation in
                    let cancelledFirst = lock.withLock {
                        count += 1
                        if cancelled { return true }
                        parked = continuation
                        return false
                    }
                    if cancelledFirst { continuation.resume(returning: .terminated) }
                }
            } onCancel: {
                let waiter = lock.withLock {
                    cancelled = true
                    wasTerminated = true
                    defer { parked = nil }
                    return parked
                }
                waiter?.resume(returning: .terminated)
            }
        } else {
            lock.withLock { count += 1 }
        }
        switch reply {
        case .answer(let golden):
            let text = try DatabaseRestoreCenterTests.goldenText(golden)
            return try JSONDecoder().decode(RestoreAnswer.self, from: Data(text.utf8))
        case .json(let text):
            return try JSONDecoder().decode(RestoreAnswer.self, from: Data(text.utf8))
        case .failure(let error):
            throw error
        case .terminated:
            throw CancellationError()
        case .launchFailure, .parked:
            throw ProcessEncryptionCLI.Failure.cliNotFound
        }
    }
}
