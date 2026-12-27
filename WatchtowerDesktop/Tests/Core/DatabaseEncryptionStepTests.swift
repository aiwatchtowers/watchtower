import Foundation
@testable import WatchtowerCore
import WatchtowerTestSupport
import XCTest

/// The launch's encryption step over a fake CLI and clock. The run's result
/// lines are Go's goldens (`cmd/testdata/db_encrypt_answers/`), so the exit
/// table here reads what the CLI really prints.
@MainActor
final class DatabaseEncryptionStepTests: XCTestCase {
    private let calls = LaunchStepRecorder()
    private let logs = LaunchStepRecorder()
    private let sleeper = LaunchStepSleeper()
    private let child = LaunchStepChild(interruptedLine: #"{"encrypted":false,"skipped":"interrupted","duration_ms":1}"#)

    private static let goldens = URL(fileURLWithPath: #filePath)
        .deletingLastPathComponent()   // Tests/Core
        .deletingLastPathComponent()   // Tests
        .deletingLastPathComponent()   // WatchtowerDesktop
        .deletingLastPathComponent()   // repo root
        .appendingPathComponent("cmd/testdata/db_encrypt_answers")

    override func tearDown() async throws {
        // A child the test left running exits, so no run task stays parked.
        child.exit(status: 0)
        sleeper.releaseAll()
    }

    // MARK: - The check

    func testNotDueSkipsEverything() async throws {
        let step = makeStep(check: .success(try goldenCheck("check_not_due.json")))
        await step.run { "/db" }
        XCTAssertEqual(calls.items, ["check"], "no chat shutdown, no daemon stop, no run")
        XCTAssertFalse(step.stoppedDaemon)
        XCTAssertEqual(step.phase, .finished)
        XCTAssertNil(step.notice)
        XCTAssertNil(step.done)
        XCTAssertEqual(logs.items, ["DB encryption: not due (nothing to encrypt)"], "spec §6.5: not due is logged")
    }

    /// `no_keychain`, `restored` and the failure cap (`gave_up`, O12) answer
    /// not due: nothing runs and no notice shows — the gave-up notice comes
    /// only from the run that reached the cap.
    func testSkippedChecksReturnSilently() async throws {
        for name in ["check_no_keychain.json", "check_restored.json", "check_gave_up.json"] {
            calls.clear()
            let step = makeStep(check: .success(try goldenCheck(name)))
            await step.run { "/db" }
            XCTAssertEqual(calls.items, ["check"], name)
            XCTAssertFalse(step.stoppedDaemon, name)
            XCTAssertNil(step.notice, name)
            XCTAssertNil(step.done, name)
        }
    }

    func testDiskShortDoesNotStopDaemon() async {
        let step = makeStep(check: .success(.fixture(diskOk: false, freeDiskBytes: 1_100_000_000, needsDiskBytes: 2_800_000_000)))
        await step.run { "/db" }
        XCTAssertEqual(calls.items, ["check"])
        XCTAssertFalse(step.stoppedDaemon)
        XCTAssertEqual(step.phase, .finished)
        XCTAssertEqual(step.notice, DatabaseEncryptionCopy.diskNotice(needs: 2_800_000_000, available: 1_100_000_000))
        XCTAssertTrue(logs.items.contains { $0.contains("2800000000 bytes of free disk needed") }, "\(logs.items)")
    }

    func testCheckFailureLogsAndContinues() async {
        let failures: [any Error] = [
            ProcessCLIFailure.timedOut,
            DecodingError.dataCorrupted(.init(codingPath: [], debugDescription: "bad JSON")),
            ProcessCLIFailure.cliNotFound
        ]
        for failure in failures {
            calls.clear()
            let before = logs.items.count
            let step = makeStep(check: .failure(failure))
            await step.run { "/db" }
            XCTAssertEqual(calls.items, ["check"], "\(failure)")
            XCTAssertEqual(step.phase, .finished)
            XCTAssertNil(step.notice)
            XCTAssertNil(step.lastCheck)
            let new = logs.items.dropFirst(before)
            XCTAssertEqual(new.filter { $0.hasPrefix("DB encryption check failed, skipping:") }.count, 1, "\(new)")
        }
    }

    /// Two unencrypted databases side by side (spec 2026-12-25 D13): the check
    /// fails with Go's sentence. The step ends quietly, so the launch goes on
    /// to open the database: no daemon stop, no run, no fresh start offered.
    func testTwoUnencryptedDatabasesEndTheStepQuietly() async throws {
        let line = try JSONDecoder().decode(EncryptionRunOutput.self, from: Data(goldenText("check_two_plaintext.json").utf8))
        let sentence = try XCTUnwrap(line.error)
        for _ in 0..<2 {
            calls.clear()
            logs.clear()
            let step = makeStep(check: .failure(ProcessEncryptionCLI.Failure.exited(1, detail: sentence)))
            await step.run { "/db" }
            XCTAssertEqual(calls.items, ["check"])
            XCTAssertFalse(step.stoppedDaemon)
            XCTAssertEqual(step.phase, .finished)
            XCTAssertNil(step.notice)
            XCTAssertNil(step.lastCheck)
            XCTAssertEqual(logs.items.count, 1, "\(logs.items)")
            XCTAssertTrue(logs.items.first?.hasSuffix(sentence) == true, "\(logs.items)")
            XCTAssertTrue(sentence.contains("watchtower.db and watchtower.db.encrypting"), sentence)
        }
    }

    func testResolveDBPathFailureCallsNoCLI() async {
        let step = makeStep(check: .success(.fixture()))
        await step.run { throw URLError(.fileDoesNotExist) }
        XCTAssertEqual(calls.items, [])
        XCTAssertEqual(step.phase, .finished)
    }

    /// The key screen reads `swapped` / `restore_offered` from the
    /// step's last check.
    func testLastCheckIsKept() async throws {
        let offered = try goldenCheck("check_swapped_restore_offered.json")
        let step = makeStep(check: .success(offered))
        let run = await startEncrypting(step)
        XCTAssertEqual(step.lastCheck, offered)
        XCTAssertEqual(step.lastCheck?.restoreOffered, true)
        child.exit(status: 0, stdout: #"{"encrypted":false,"skipped":"not_due"}"#)
        await run.value
        XCTAssertEqual(step.lastCheck, offered)
    }

    // MARK: - The run

    func testDueEndsChatThenStopsDaemonThenEncrypts() async throws {
        let step = makeStep(check: .success(.fixture(dbBytes: 2_000_000_000)))
        let run = await startEncrypting(step)
        XCTAssertEqual(step.phase, .encrypting(bytes: 2_000_000_000))
        XCTAssertTrue(step.stoppedDaemon)
        XCTAssertTrue(step.isRunning)
        XCTAssertEqual(calls.items, ["check", "chatShutdown", "stopDaemon", "startEncrypt"])
        child.exit(status: 0, stdout: try goldenText("encrypted.json"))
        await run.value
        XCTAssertEqual(step.phase, .finished)
        XCTAssertFalse(step.isRunning)
    }

    func testDaemonStopRunsThroughSerializer() async {
        let step = makeStep(check: .success(.fixture()))
        let calls = calls
        step.serializeDaemonStop = { stop in
            calls.append("queued")
            await stop()
        }
        let run = await startEncrypting(step)
        XCTAssertEqual(calls.items, ["check", "chatShutdown", "queued", "stopDaemon", "startEncrypt"])
        child.exit(status: 0)
        await run.value
    }

    func testStartFailureContinues() async {
        let step = makeStep(check: .success(.fixture()), startFails: true)
        await step.run { "/db" }
        XCTAssertEqual(calls.items, ["check", "chatShutdown", "stopDaemon", "startEncrypt"])
        XCTAssertEqual(step.phase, .finished)
        XCTAssertNil(step.notice)
        XCTAssertTrue(logs.items.contains { $0.contains("could not start") })
    }

    func testPhaseLineIsLogged() async {
        let step = makeStep(check: .success(.fixture()))
        let run = await startEncrypting(step)
        cli.emitPhase()
        child.exit(status: 0)
        await run.value
        XCTAssertTrue(logs.items.contains("DB encryption: the export started"), "\(logs.items)")
    }

    func testSecondRunIsNoOp() async throws {
        let step = makeStep(check: .success(.fixture()))
        let run = await startEncrypting(step)
        // While the first run encrypts…
        await step.run { "/db" }
        XCTAssertEqual(calls.items.filter { $0 == "check" }.count, 1)
        child.exit(status: 0, stdout: try goldenText("encrypted.json"))
        await run.value
        // …and once it has finished.
        await step.run { "/db" }
        XCTAssertEqual(calls.items, ["check", "chatShutdown", "stopDaemon", "startEncrypt"])
        XCTAssertEqual(step.phase, .finished)
    }

    // MARK: - Exits (spec §6.6, the brief's table)

    func testExit0EncryptedWatchtowerDBIsDone() async throws {
        let step = makeStep(check: .success(.fixture()))
        let run = await startEncrypting(step)
        child.exit(status: 0, stdout: try goldenText("encrypted_with_copies.json"))
        await run.value
        XCTAssertEqual(step.done, EncryptionDone(
            keyID: "k-0123456789abcdef",
            copies: [PlaintextCopy(name: "watchtower.db.bak-20260101", bytes: 600_064)]
        ))
        XCTAssertNil(step.notice)
        XCTAssertTrue(logs.items.contains { $0.hasPrefix("DB encrypted (watchtower.db, agentlog.db)") }, "\(logs.items)")
    }

    /// An `agentlog.db`-only run (a Stage 2 `watchtower.db` beside an old
    /// plaintext agent log) gets no done notice.
    func testDoneOnlyWhenWatchtowerDBEncrypted() async {
        let step = makeStep(check: .success(.fixture()))
        let run = await startEncrypting(step)
        child.exit(status: 0, stdout: #"{"encrypted":true,"files":["agentlog.db"],"key_id":"k-1","bytes":10,"duration_ms":7}"#)
        await run.value
        XCTAssertNil(step.done)
        XCTAssertNil(step.notice)
        XCTAssertTrue(logs.items.contains { $0.hasPrefix("DB encrypted (agentlog.db)") }, "\(logs.items)")
    }

    /// A Skip held to the end of `watchtower.db` exits 4 with that file
    /// done; the done notice still follows.
    func testDoneAfterInterruptedRunThatEncryptedWatchtowerDB() async throws {
        let step = makeStep(check: .success(.fixture()))
        let run = await startEncrypting(step)
        child.exit(status: 4, stdout: try goldenText("interrupted_after_watchtower.json"))
        await run.value
        XCTAssertEqual(step.done?.keyID, "k-0123456789abcdef")
        XCTAssertEqual(step.done?.copies.map(\.name), ["watchtower.db.bak-20260101"])
        XCTAssertNil(step.notice)
        XCTAssertTrue(logs.items.contains { $0.contains("interrupted") }, "\(logs.items)")
    }

    func testExit0SkipsShowNothing() async throws {
        for name in ["not_due.json", "no_keychain.json", "skipped_restored.json", "restore_finished_by_if_due.json"] {
            logs.clear()
            let output = try await runExit(0, golden: name)
            XCTAssertNil(output.notice, name)
            XCTAssertNil(output.done, name)
            XCTAssertTrue(logs.items.contains { $0.hasPrefix("DB encryption: nothing done") }, "\(name): \(logs.items)")
        }
    }

    func testExit1FailureShowsFailedNotice() async throws {
        for name in ["failed.json", "key_missing.json", "locked.json", "orphan_temp.json", "two_plaintext.json", "unfinished_restore.json"] {
            logs.clear()
            let output = try await runExit(1, golden: name)
            XCTAssertEqual(output.notice, DatabaseEncryptionCopy.failedNotice, name)
            XCTAssertTrue(logs.items.contains { $0.hasPrefix("DB encryption failed:") }, name)
        }
    }

    /// Try Again's fresh step keeps the notice the previous one still
    /// shows; its own run's notice replaces it.
    func testCarryOverNoticeKeepsTheUnansweredOne() async throws {
        let previous = try await runExit(1, golden: "gave_up.json")
        let notDue = makeStep(check: .success(try goldenCheck("check_gave_up.json")))
        notDue.carryOverNotice(from: previous)
        await notDue.run { "/db" }
        XCTAssertEqual(notDue.notice, DatabaseEncryptionCopy.gaveUpNotice, "a silent check keeps it")

        let failing = try await runExit(1, golden: "failed.json")
        let replaced = DatabaseEncryptionStep(
            cli: FakeEncryptionCLI(calls: LaunchStepRecorder(), result: .success(.fixture()), child: {
                let child = LaunchStepChild()
                child.exit(status: 5, stdout: #"{"encrypted":false,"skipped":"in_use"}"#)
                return child
            }()),
            stopDaemon: {}, sleep: { await LaunchStepSleeper.instant($0) }, log: { _ in }
        )
        replaced.carryOverNotice(from: failing)
        XCTAssertEqual(replaced.notice, DatabaseEncryptionCopy.failedNotice)
        await replaced.run { "/db" }
        XCTAssertEqual(replaced.notice, DatabaseEncryptionCopy.inUseNotice, "the run's own notice wins")

        previous.dismissNotice()
        let afterDismiss = makeStep(check: .success(try goldenCheck("check_not_due.json")))
        afterDismiss.carryOverNotice(from: previous)
        XCTAssertNil(afterDismiss.notice, "a dismissed notice is not carried")
    }

    func testExit1WithoutResultLineShowsFailedNotice() async {
        let step = makeStep(check: .success(.fixture()))
        let run = await startEncrypting(step)
        child.exit(status: 1, stdout: "not json", stderr: "boom")
        await run.value
        XCTAssertEqual(step.notice, DatabaseEncryptionCopy.failedNotice)
        XCTAssertTrue(logs.items.contains { $0.hasPrefix("DB encryption: no result line (exit 1)") }, "\(logs.items)")
        XCTAssertTrue(logs.items.contains { $0.hasPrefix("DB encryption failed:") && $0.contains("boom") }, "\(logs.items)")
    }

    func testExit1GaveUpShowsGaveUpNotice() async throws {
        let output = try await runExit(1, golden: "gave_up.json")
        XCTAssertEqual(output.notice, DatabaseEncryptionCopy.gaveUpNotice)
        output.dismissNotice()
        XCTAssertNil(output.notice)
    }

    /// O12: the run refused at the cap (`skipped: gave_up`, exit 1, no
    /// error) is silent; only the run that reached the cap shows the notice.
    func testExit1CapRefusalIsSilent() async throws {
        let output = try await runExit(1, golden: "skipped_gave_up.json")
        XCTAssertNil(output.notice)
        XCTAssertTrue(logs.items.contains { $0.contains("failure cap") }, "\(logs.items)")
    }

    func testExit2DiskShowsDiskNoticeFromCheck() async throws {
        let step = makeStep(check: .success(.fixture(freeDiskBytes: 9_000, needsDiskBytes: 8_000)))
        let run = await startEncrypting(step)
        child.exit(status: 2, stdout: try goldenText("disk.json"))
        await run.value
        XCTAssertEqual(step.notice, DatabaseEncryptionCopy.diskNotice(needs: 8_000, available: 9_000))
    }

    func testExit3DaemonRunningIsLogged() async throws {
        let output = try await runExit(3, golden: "daemon_running.json")
        XCTAssertNil(output.notice)
        XCTAssertTrue(logs.items.contains { $0.contains("the daemon is still running") }, "\(logs.items)")
    }

    func testExit4InterruptedIsLogged() async throws {
        let output = try await runExit(4, golden: "interrupted.json")
        XCTAssertNil(output.notice)
        XCTAssertNil(output.done)
        XCTAssertTrue(logs.items.contains { $0.contains("interrupted") }, "\(logs.items)")
    }

    func testExit5InUseShowsInUseNotice() async throws {
        let output = try await runExit(5, golden: "in_use.json")
        XCTAssertEqual(output.notice, DatabaseEncryptionCopy.inUseNotice)
    }

    func testExit6BusyIsLogged() async throws {
        let output = try await runExit(6, golden: "busy.json")
        XCTAssertNil(output.notice)
        XCTAssertTrue(logs.items.contains { $0.contains("another encryption is running") }, "\(logs.items)")
    }

    func testExit7UnsupportedShowsUnsupportedNotice() async throws {
        let output = try await runExit(7, golden: "unsupported_fs.json")
        XCTAssertEqual(output.notice, DatabaseEncryptionCopy.unsupportedNotice)
    }

    func testSignalExitIsLogged() async {
        let step = makeStep(check: .success(.fixture()))
        let run = await startEncrypting(step)
        child.exit(status: 9, reason: .uncaughtSignal, stderr: "partial")
        await run.value
        XCTAssertTrue(logs.items.contains { $0.contains("killed by signal 9") && $0.contains("partial") }, "\(logs.items)")
        XCTAssertNil(step.notice)
        XCTAssertNil(step.done)
    }

    /// An exit whose result line names another skip is not that skip: no
    /// notice, stderr logged.
    func testUnexpectedCombinationIsLoggedWithStderr() async throws {
        let rows: [(Int32, String)] = [(2, "in_use.json"), (5, "disk.json"), (7, "")]
        for (status, name) in rows {
            logs.clear()
            let stdout = name.isEmpty ? "" : try goldenText(name)
            let output = try await runExit(status, stdout: stdout, stderr: "odd \(status)")
            XCTAssertNil(output.notice, "\(status)")
            XCTAssertTrue(
                logs.items.contains { $0.contains("exit status \(status)") && $0.contains("odd \(status)") },
                "\(status): \(logs.items)"
            )
        }
    }

    func testExit0WithoutResultLineLogsStderr() async throws {
        let output = try await runExit(0, stdout: "", stderr: "warning: something")
        XCTAssertNil(output.notice)
        XCTAssertNil(output.done)
        XCTAssertEqual(logs.items.count, 1, "the missing line is logged once: \(logs.items)")
        XCTAssertTrue(logs.items.contains { $0.contains("exit 0 without a result line") && $0.contains("warning: something") })
    }

    /// A run that only repaired an earlier run's state encrypts no file: its
    /// own log line, no done notice.
    func testExit0RepairRunIsLogged() async throws {
        let output = try await runExit(0, stdout: #"{"encrypted":true,"duration_ms":12}"#, stderr: "")
        XCTAssertNil(output.notice)
        XCTAssertNil(output.done)
        XCTAssertTrue(logs.items.contains { $0.contains("state repaired, no file encrypted") }, "\(logs.items)")
        XCTAssertFalse(logs.items.contains { $0.hasPrefix("DB encrypted (") }, "\(logs.items)")
    }

    /// Every `skipped` value a result golden carries, at its Go exit
    /// (`encryptExitCodes` in cmd/db_encrypt.go, written to
    /// `cmd/testdata/dbencrypt/exit_codes.json` by Go's
    /// `TestEncryptExitCodes_Golden`), is one the exit table handles: a new
    /// Go skip, or a skip moved to another exit, lands in the catch-all and
    /// fails here.
    func testEveryGoldenSkipIsHandled() async throws {
        let exitsFile = Self.goldens.deletingLastPathComponent().appendingPathComponent("dbencrypt/exit_codes.json")
        let exits = try JSONDecoder().decode([String: Int32].self, from: Data(contentsOf: exitsFile))
        XCTAssertFalse(exits.isEmpty, "no exits in \(exitsFile.lastPathComponent)")
        let names = try FileManager.default.contentsOfDirectory(atPath: Self.goldens.path).filter { $0.hasSuffix(".json") }
        var seen: Set<String> = []
        for name in names.sorted() {
            let data = Data(try goldenText(name).utf8)
            guard let line = try? JSONDecoder().decode(EncryptionRunOutput.self, from: data),
                  let skipped = line.skipped else { continue }
            seen.insert(skipped)
            let status = try XCTUnwrap(exits[skipped], "\(name): skip \(skipped) has no exit in the table")
            logs.clear()
            _ = try await runExit(status, golden: name)
            XCTAssertFalse(
                logs.items.contains { $0.contains("ended with exit status") }, "\(name): \(skipped) unhandled: \(logs.items)"
            )
        }
        XCTAssertEqual(seen, Set(exits.keys), "a skip in the table with no golden")
    }

    // MARK: - Skip

    func testSkipAppearsAt15sAndSendsSIGTERM() async throws {
        let step = makeStep(check: .success(.fixture()))
        let run = await startEncrypting(step)
        await tick(14, step)
        XCTAssertEqual(step.elapsedSeconds, 14)
        XCTAssertFalse(step.canSkip)
        step.skip()
        XCTAssertEqual(child.terminateCount, 0, "Skip before 15 s does nothing")
        await tick(1, step)
        XCTAssertTrue(step.canSkip)
        step.skip()
        XCTAssertEqual(child.terminateCount, 1)
        XCTAssertFalse(step.canSkip, "Skip is sent once")
        child.exit(status: 4, stdout: try goldenText("interrupted.json"))
        await run.value
        XCTAssertFalse(step.canSkip)
        XCTAssertNil(step.notice)
    }

    /// Skip lands between ticks: ten ticks after it may be under 10 s, so the
    /// SIGKILL waits for the eleventh — strictly more than the threshold.
    func testSIGKILLTenSecondsAfterIgnoredSkip() async {
        let step = makeStep(check: .success(.fixture()))
        let run = await startEncrypting(step)
        await tick(15, step)
        step.skip()
        XCTAssertEqual(child.terminateCount, 1)
        await tick(DatabaseEncryptionStep.killAfterSkipSeconds, step)
        XCTAssertEqual(child.killCount, 0)
        await tick(1, step)
        XCTAssertEqual(child.killCount, 1)
        child.exit(status: 9, reason: .uncaughtSignal)
        await run.value
        XCTAssertEqual(step.phase, .finished)
        XCTAssertEqual(child.killCount, 1)
    }

    // MARK: - Quit

    func testQuitDuringCheckCancels() async {
        let parked = LaunchStepParkedCheck()
        let step = makeStep(check: .success(.fixture()), parkedCheck: parked)
        let run = Task { await step.run { "/db" } }
        await untilTurn { parked.isParked }
        XCTAssertTrue(step.isRunning)
        await step.terminateForQuit()
        await run.value
        XCTAssertTrue(parked.wasCancelled, "the check's task is cancelled, which terminates its child")
        XCTAssertTrue(logs.items.contains("DB encryption check cancelled by quit"), "\(logs.items)")
        XCTAssertEqual(calls.items, ["check"], "no chat shutdown, no daemon stop, no run after a quit")
        XCTAssertEqual(step.phase, .finished)
    }

    func testQuitDuringDaemonStopStartsNoRun() async {
        let calls = calls
        let box = EncryptionStepBox()
        let step = DatabaseEncryptionStep(
            cli: FakeEncryptionCLI(calls: calls, result: .success(.fixture()), child: child),
            stopDaemon: { @MainActor in
                calls.append("stopDaemon")
                await box.step?.terminateForQuit()
            },
            sleep: { await LaunchStepSleeper.instant($0) },
            log: { _ in }
        )
        box.step = step
        await step.run { "/db" }
        XCTAssertEqual(calls.items, ["check", "chatShutdown", "stopDaemon"])
        XCTAssertEqual(step.phase, .finished)
    }

    /// The quit SIGTERMs the child and returns once it exits; a child still
    /// alive `quitGrace` later gets SIGKILL.
    func testQuitDuringRunTerminatesChild() async {
        let step = makeStep(check: .success(.fixture()))
        let run = await startEncrypting(step)
        let quit = Task { await step.terminateForQuit() }
        // The ticker's sleep and the grace's.
        await untilTurn { self.child.terminateCount == 1 && self.sleeper.pendingCount == 2 }
        XCTAssertEqual(child.killCount, 0)
        sleeper.releaseAll()
        await quit.value
        XCTAssertEqual(child.killCount, 1)
        XCTAssertTrue(logs.items.contains { $0.contains("did not exit") }, "\(logs.items)")
        child.exit(status: 9, reason: .uncaughtSignal)
        await run.value
        XCTAssertEqual(step.phase, .finished)
        await step.terminateForQuit()
        XCTAssertEqual(child.terminateCount, 1, "no-op once the step has finished")
    }

    func testQuitDuringRunReturnsWhenChildExitsInGrace() async {
        child.exitsOnTerminate = true
        let step = makeStep(check: .success(.fixture()))
        let run = await startEncrypting(step)
        await step.terminateForQuit()
        await run.value
        XCTAssertEqual(child.terminateCount, 1)
        XCTAssertEqual(child.killCount, 0, "the child exited within the grace")
        XCTAssertEqual(step.phase, .finished)
    }

    // MARK: - Helpers

    private var cli = FakeEncryptionCLI(calls: LaunchStepRecorder(), result: .success(.fixture()), child: LaunchStepChild())

    private func makeStep(
        check: Result<EncryptionCheck, Error>,
        startFails: Bool = false,
        parkedCheck: LaunchStepParkedCheck? = nil
    ) -> DatabaseEncryptionStep {
        cli = FakeEncryptionCLI(
            calls: calls, result: check, child: child, startFails: startFails, parkedCheck: parkedCheck
        )
        let calls = calls
        let sleeper = sleeper
        let logs = logs
        return DatabaseEncryptionStep(
            cli: cli,
            stopDaemon: { calls.append("stopDaemon") },
            sleep: { _ in await sleeper.sleep() },
            log: { logs.append($0) }
        )
    }

    /// Runs a due step whose child exits with `status` and `golden`'s line;
    /// returns the finished step.
    private func runExit(_ status: Int32, golden: String) async throws -> DatabaseEncryptionStep {
        try await runExit(status, stdout: goldenText(golden), stderr: "")
    }

    private func runExit(_ status: Int32, stdout: String, stderr: String) async throws -> DatabaseEncryptionStep {
        let child = LaunchStepChild()
        let step = DatabaseEncryptionStep(
            cli: FakeEncryptionCLI(calls: LaunchStepRecorder(), result: .success(.fixture()), child: child),
            stopDaemon: {},
            sleep: { await LaunchStepSleeper.instant($0) },
            log: { [logs] in logs.append($0) }
        )
        child.exit(status: status, stdout: stdout, stderr: stderr)
        await step.run { "/db" }
        XCTAssertEqual(step.phase, .finished)
        return step
    }

    /// Starts `run` and returns once the step is encrypting and its ticker
    /// waits on the first sleep.
    private func startEncrypting(_ step: DatabaseEncryptionStep) async -> Task<Void, Never> {
        let run = Task { await step.run { "/db" } }
        await untilTurn { step.phase != .idle && step.phase != .checking && self.sleeper.pendingCount == 1 }
        return run
    }

    /// Lets `n` one-second sleeps elapse, each fully processed by the step.
    private func tick(_ n: Int, _ step: DatabaseEncryptionStep) async {
        for _ in 0..<n {
            let before = step.elapsedSeconds
            sleeper.releaseOne()
            await untilTurn { step.elapsedSeconds == before + 1 && self.sleeper.pendingCount == 1 }
        }
    }

    private func goldenText(_ name: String) throws -> String {
        try String(contentsOf: Self.goldens.appendingPathComponent(name), encoding: .utf8)
    }

    private func goldenCheck(_ name: String) throws -> EncryptionCheck {
        try JSONDecoder().decode(EncryptionCheck.self, from: Data(goldenText(name).utf8))
    }
}

// MARK: - Fakes

private enum ProcessCLIFailure: Error {
    case timedOut, cliNotFound
}

private struct FakeEncryptionCLI: EncryptionCLI {
    struct StartFailed: Error {}
    let calls: LaunchStepRecorder
    let result: Result<EncryptionCheck, Error>
    let child: LaunchStepChild
    var startFails = false
    var parkedCheck: LaunchStepParkedCheck?
    private let phase = PhaseBox()

    init(
        calls: LaunchStepRecorder,
        result: Result<EncryptionCheck, Error>,
        child: LaunchStepChild,
        startFails: Bool = false,
        parkedCheck: LaunchStepParkedCheck? = nil
    ) {
        self.calls = calls
        self.result = result
        self.child = child
        self.startFails = startFails
        self.parkedCheck = parkedCheck
    }

    func check() async throws -> EncryptionCheck {
        calls.append("check")
        if let parkedCheck {
            await parkedCheck.park()
            try Task.checkCancellation()
        }
        return try result.get()
    }

    func chatShutdown() async {
        calls.append("chatShutdown")
    }

    func startEncrypt(onPhase: @escaping @Sendable () -> Void) throws -> any CompactionChild {
        calls.append("startEncrypt")
        if startFails { throw StartFailed() }
        phase.handler = onPhase
        return child
    }

    /// The child prints its `{"phase":"encrypt"}` line.
    func emitPhase() {
        phase.handler?()
    }
}

private final class PhaseBox: @unchecked Sendable {
    private let lock = NSLock()
    private var stored: (@Sendable () -> Void)?
    var handler: (@Sendable () -> Void)? {
        get { lock.withLock { stored } }
        set { lock.withLock { stored = newValue } }
    }
}

@MainActor
private final class EncryptionStepBox {
    var step: DatabaseEncryptionStep?
}

private extension EncryptionCheck {
    static func fixture(
        dbBytes: Int64 = 1_000,
        diskOk: Bool = true,
        freeDiskBytes: Int64 = 10_000,
        needsDiskBytes: Int64 = 2_000
    ) -> EncryptionCheck {
        EncryptionCheck(
            due: true, reason: "plaintext", files: ["watchtower.db", "agentlog.db"], dbBytes: dbBytes,
            walBytes: 0, freeDiskBytes: freeDiskBytes, needsDiskBytes: needsDiskBytes, diskOk: diskOk,
            skipped: "", failures: 0, swapped: false, restoreOffered: false
        )
    }
}
