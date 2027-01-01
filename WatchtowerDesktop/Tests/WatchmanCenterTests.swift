import GRDB
import XCTest
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

/// Answers `watchman status` and `profile` with the current fixtures; holds
/// `learn` and `backtest` on a gate until the test releases them; answers the
/// edit verbs (`profile set|unpin`, `instruct`) at once, keeping the
/// `--text-file` contents (a file's, or stdin's for `-`) as the CLI read them.
private final class ScriptedWatchmanRunner: CLIRunnerProtocol, @unchecked Sendable {
    private let lock = NSLock()
    private var calls: [[String]] = []
    private var origins: [CLIOrigin] = []
    private var waiters: [(verb: String, continuation: CheckedContinuation<Void, Never>)] = []
    private var statusJSON: String
    private var statusError: Error?
    private var verbResult = CLICapturedResult(stdout: Data(#"{"ok":true}"#.utf8), exitCode: 0)
    private var currentGate = AsyncGate()
    private var profileJSON = WatchmanStatusFixtures.profile
    private var readErrors: [String: Error] = [:]
    private var editResult = CLICapturedResult(stdout: Data(), exitCode: 0)
    private var editError: Error?
    private var textFiles: [String] = []
    private var heldReads: [String: AsyncGate] = [:]
    private var heldArrived: Set<String> = []
    private var heldWaiters: [(verb: String, continuation: CheckedContinuation<Void, Never>)] = []

    /// The gate the next `learn`/`backtest` call waits on.
    var gate: AsyncGate { lock.withLock { currentGate } }
    func newGate() { lock.withLock { currentGate = AsyncGate() } }

    init(status: String) { statusJSON = status }

    var invocations: [[String]] { lock.withLock { calls } }
    /// The origins `learn`/`backtest` named (model commands, `captureModel`).
    var modelOrigins: [CLIOrigin] { lock.withLock { origins } }
    func setStatus(_ json: String) { lock.withLock { statusJSON = json; statusError = nil } }
    func failStatus(_ error: Error) { lock.withLock { statusError = error } }
    func setVerbResult(_ result: CLICapturedResult) { lock.withLock { verbResult = result } }
    func setProfile(_ json: String) { lock.withLock { profileJSON = json } }
    /// Fails reads of `verb` (`profile`) until set to nil.
    func failRead(_ verb: String, _ error: Error?) { lock.withLock { readErrors[verb] = error } }
    func setEditResult(_ result: CLICapturedResult) { lock.withLock { editResult = result } }
    func failEdit(_ error: Error) { lock.withLock { editError = error } }
    /// Holds the next read of `verb` after it took its reply, until the
    /// returned gate is released (a read overtaken by a newer one).
    func holdNextRead(_ verb: String) -> AsyncGate {
        let gate = AsyncGate()
        lock.withLock {
            heldReads[verb] = gate
            heldArrived.remove(verb)
        }
        return gate
    }
    /// Returns once the held read of `verb` has taken its reply and waits.
    func untilHeld(_ verb: String) async {
        await withCheckedContinuation { (continuation: CheckedContinuation<Void, Never>) in
            let now = lock.withLock { () -> Bool in
                if heldArrived.contains(verb) { return true }
                heldWaiters.append((verb, continuation))
                return false
            }
            if now { continuation.resume() }
        }
    }
    /// The `--text-file` contents each `profile set` read.
    var textFileContents: [String] { lock.withLock { textFiles } }
    /// The `--text-file` paths each `profile set` was given.
    var textFilePaths: [String] {
        invocations.compactMap { args in args.firstIndex(of: "--text-file").map { args[$0 + 1] } }
    }

    /// Returns once a call whose second argument is `verb` was made.
    func untilCalled(_ verb: String) async {
        await withCheckedContinuation { (continuation: CheckedContinuation<Void, Never>) in
            let now = lock.withLock { () -> Bool in
                if calls.contains(where: { $0.dropFirst().first == verb }) { return true }
                waiters.append((verb, continuation))
                return false
            }
            if now { continuation.resume() }
        }
    }

    func run(args: [String]) async throws -> Data {
        record(args)
        let verb = args.dropFirst().first ?? ""
        let (json, error) = lock.withLock { () -> (String, Error?) in
            switch verb {
            case "profile": (profileJSON, readErrors[verb])
            default: (statusJSON, statusError)
            }
        }
        if let held = lock.withLock({ heldReads.removeValue(forKey: verb) }) {
            let ready = lock.withLock { () -> [CheckedContinuation<Void, Never>] in
                heldArrived.insert(verb)
                let ready = heldWaiters.filter { $0.verb == verb }.map(\.continuation)
                heldWaiters.removeAll { $0.verb == verb }
                return ready
            }
            ready.forEach { $0.resume() }
            await held.wait()
        }
        if let error { throw error }
        return Data(json.utf8)
    }

    func captureModel(args: [String], origin: CLIOrigin, timeout: TimeInterval) async throws -> CLICapturedResult {
        lock.withLock { origins.append(origin) }
        return try await capture(args: args, timeout: timeout)
    }

    func capture(args: [String], stdin: Data, timeout: TimeInterval) async throws -> CLICapturedResult {
        lock.withLock { textFiles.append(String(bytes: stdin, encoding: .utf8) ?? "<not UTF-8>") }
        return try await capture(args: args, timeout: timeout)
    }

    func capture(args: [String], timeout: TimeInterval) async throws -> CLICapturedResult {
        record(args)
        let verb = args.dropFirst().first
        guard verb == "profile" || verb == "instruct" else {
            await lock.withLock { currentGate }.wait()
            return lock.withLock { verbResult }
        }
        if let index = args.firstIndex(of: "--text-file"), args[index + 1] != "-" {
            let text = (try? String(contentsOfFile: args[index + 1], encoding: .utf8)) ?? "<missing>"
            lock.withLock { textFiles.append(text) }
        }
        let (result, error) = lock.withLock { (editResult, editError) }
        if let error { throw error }
        return result
    }

    private func record(_ args: [String]) {
        let ready = lock.withLock { () -> [CheckedContinuation<Void, Never>] in
            calls.append(args)
            let verb = args.dropFirst().first
            let ready = waiters.filter { $0.verb == verb }.map(\.continuation)
            waiters.removeAll { $0.verb == verb }
            return ready
        }
        ready.forEach { $0.resume() }
    }
}

/// Counts the center's waits (its injected sleep runs off the main actor).
private final class LockedCounter: @unchecked Sendable {
    private let lock = NSLock()
    private var count = 0
    var value: Int { lock.withLock { count } }
    func increment() -> Int { lock.withLock { count += 1; return count } }
}

@MainActor
final class WatchmanCenterTests: XCTestCase {
    private typealias Fixtures = WatchmanStatusFixtures

    func testLoadingToNotLearnedToLearningToNeverRunToResults() async throws {
        let runner = ScriptedWatchmanRunner(status: Fixtures.notLearned)
        let center = WatchmanCenter(runner: runner)
        XCTAssertEqual(center.state, .loading)

        await center.load()
        XCTAssertEqual(center.state, .notLearned(Fixtures.status(Fixtures.notLearned)))
        XCTAssertFalse(center.needsPolling)

        let learn = Task { await center.startLearning(workbench: 2) }
        await runner.untilCalled("learn")
        XCTAssertEqual(center.state, .learning(Fixtures.status(Fixtures.notLearned), workbench: 2))
        XCTAssertTrue(center.needsPolling)
        XCTAssertEqual(runner.invocations.last,
                       ["watchman", "learn", "--workbench", "2", "--start", "--json"])
        runner.setStatus(Fixtures.neverRun)
        runner.gate.release()
        await learn.value
        XCTAssertEqual(center.state, .neverRun(Fixtures.status(Fixtures.neverRun)))
        XCTAssertTrue(center.learningHere.isEmpty)

        runner.newGate()
        let run = Task { await center.runBacktest(workbench: 1) }
        await runner.untilCalled("backtest")
        XCTAssertEqual(center.state, .running(Fixtures.status(Fixtures.neverRun), progress: ""))
        XCTAssertEqual(runner.invocations.last, ["watchman", "backtest", "--workbench", "1", "--json"])
        runner.setStatus(Fixtures.results)
        runner.gate.release()
        await run.value
        XCTAssertEqual(runner.modelOrigins, [.owner, .owner], "learn and backtest are the owner's model commands")
        XCTAssertEqual(center.state, .results(Fixtures.status(Fixtures.results)))
        XCTAssertNil(center.notices[1])
        XCTAssertFalse(center.needsPolling)
    }

    func testRelabellingNeverStartsABacktest() async {
        let runner = ScriptedWatchmanRunner(status: Fixtures.relabelling)
        runner.gate.release()
        let center = WatchmanCenter(runner: runner)
        await center.load()
        await center.runBacktest(workbench: 1)
        XCTAssertFalse(runner.invocations.contains { $0.dropFirst().first == "backtest" })
        XCTAssertTrue(center.backtestHere.isEmpty)
        // Once the pass is done the same call starts the run.
        runner.setStatus(Fixtures.results)
        await center.load()
        await center.runBacktest(workbench: 1)
        XCTAssertTrue(runner.invocations.contains { $0.dropFirst().first == "backtest" })
    }

    func testBacktestBusyShowsTheNotice() async {
        let runner = ScriptedWatchmanRunner(status: Fixtures.neverRun)
        runner.gate.release()
        runner.setVerbResult(CLICapturedResult(stdout: Data(#"{"ok":false,"error":"busy"}"#.utf8), exitCode: 1))
        let center = WatchmanCenter(runner: runner)
        await center.load()
        await center.runBacktest(workbench: 1)
        XCTAssertEqual(center.notices[1], WatchmanSettingsCopy.busy)
        XCTAssertEqual(center.state, .neverRun(Fixtures.status(Fixtures.neverRun)))
    }

    /// A run that started and failed is the status's `failed` row with its
    /// error: no second line under it.
    func testStartedBacktestFailureShowsOnlyTheFailedRow() async {
        let runner = ScriptedWatchmanRunner(status: Fixtures.results)
        runner.gate.release()
        runner.setVerbResult(CLICapturedResult(
            stdout: Data(#"{"ok":false,"workbench":1,"backtest_id":8,"status":"failed","verdict":"","cost_usd":0,"categories":[]}"#.utf8),
            exitCode: 1, stderr: "the AI provider hit your plan limit"))
        let center = WatchmanCenter(runner: runner)
        await center.load()
        runner.setStatus(Fixtures.failed)
        await center.runBacktest(workbench: 1)
        XCTAssertNil(center.notices[1])
        XCTAssertEqual(center.state, .failed(Fixtures.status(Fixtures.failed),
                                             message: "the AI provider hit your plan limit"))
    }

    /// A call that never got to a row (refused, binary missing) keeps its line.
    func testBacktestThatNeverStartedKeepsItsNotice() async {
        let runner = ScriptedWatchmanRunner(status: Fixtures.neverRun)
        runner.gate.release()
        runner.setVerbResult(CLICapturedResult(stdout: Data(), exitCode: 1, stderr: "refused under an agent\nmore"))
        let center = WatchmanCenter(runner: runner)
        await center.load()
        await center.runBacktest(workbench: 1)
        XCTAssertEqual(center.notices[1], "refused under an agent")
        XCTAssertEqual(center.state, .neverRun(Fixtures.status(Fixtures.neverRun)))
    }

    func testLearnFailureKeepsTheRowLearningWithItsLine() async {
        let runner = ScriptedWatchmanRunner(status: Fixtures.notLearned)
        runner.gate.release()
        runner.setVerbResult(CLICapturedResult(
            stdout: Data(#"{"ok":false,"workbench":2,"error":"label reply not JSON","watchman_on":true}"#.utf8),
            exitCode: 1))
        let center = WatchmanCenter(runner: runner)
        await center.load()
        runner.setStatus(Fixtures.learning)
        await center.startLearning(workbench: 2)
        XCTAssertEqual(center.notices[2], WatchmanSettingsCopy.learnFailed("label reply not JSON"))
        XCTAssertEqual(center.state, .learning(Fixtures.status(Fixtures.learning), workbench: 2))
    }

    func testCLIFailureIsReadFailedAndRetryRecovers() async {
        let runner = ScriptedWatchmanRunner(status: Fixtures.results)
        runner.failStatus(CLIRunnerError.nonZeroExit(code: 1, stderr: "database is locked\nmore"))
        let center = WatchmanCenter(runner: runner)
        await center.load()
        XCTAssertEqual(center.state, .readFailed("database is locked"))

        runner.setStatus(Fixtures.results)
        await center.load()
        XCTAssertEqual(center.state, .results(Fixtures.status(Fixtures.results)))
        XCTAssertNil(center.readError)
    }

    /// A reread that fails while polling keeps the status on screen.
    func testFailedRereadKeepsTheLastStatus() async {
        let runner = ScriptedWatchmanRunner(status: Fixtures.running)
        let center = WatchmanCenter(runner: runner)
        await center.load()
        runner.failStatus(CLIRunnerError.nonZeroExit(code: 1, stderr: "database is locked"))
        await center.load()
        XCTAssertEqual(center.state, .running(Fixtures.status(Fixtures.running),
                                              progress: "ux_text, 18 of 30 · 3 of 8 categories done"))
        XCTAssertEqual(center.readError, "database is locked")
        runner.setStatus(Fixtures.running)
        await center.load()
        XCTAssertNil(center.readError)
    }

    func testStatusPollsWhileABacktestRunsElsewhere() async {
        let runner = ScriptedWatchmanRunner(status: Fixtures.running)
        // The run finishes while the center waits between reads.
        let center = WatchmanCenter(runner: runner) { _ in runner.setStatus(Fixtures.results) }
        await center.watch()
        XCTAssertEqual(center.state, .results(Fixtures.status(Fixtures.results)))
        // Two status reads; the profile is read once, after the first.
        let statusReads = runner.invocations.filter { $0 == ["watchman", "status", "--json"] }
        XCTAssertEqual(statusReads.count, 2)
        XCTAssertEqual(runner.invocations.count, 3)
    }

    func testPollsWhileRelabellingAndStopsWhenIdle() async {
        let runner = ScriptedWatchmanRunner(status: Fixtures.relabelling)
        let center = WatchmanCenter(runner: runner)
        await center.load()
        XCTAssertTrue(center.needsPolling)
        runner.setStatus(Fixtures.results)
        await center.load()
        XCTAssertFalse(center.needsPolling)
    }

    /// The strip follows its workbench's learning: rereads every
    /// `learningPollInterval` until it is learned; another workbench, or
    /// none, reads once.
    func testRereadFollowsLearningUntilLearned() async {
        let runner = ScriptedWatchmanRunner(status: Fixtures.learning)
        let waits = LockedCounter()
        // acme-api (2) finishes learning during the second wait.
        let center = WatchmanCenter(runner: runner) { interval in
            XCTAssertEqual(interval, WatchmanCenter.learningPollInterval)
            if waits.increment() == 2 { runner.setStatus(Fixtures.neverRun) }
        }
        await center.reread(followingLearning: 2)
        let statusReads = { runner.invocations.filter { $0 == ["watchman", "status", "--json"] }.count }
        XCTAssertEqual(statusReads(), 3)
        XCTAssertEqual(waits.value, 2)

        runner.setStatus(Fixtures.learning)
        await center.reread(followingLearning: 3)
        await center.reread(followingLearning: nil)
        XCTAssertEqual(statusReads(), 5, "acme-web is not on, nil follows nothing: one read each")
    }

    // MARK: - Editing (phase 2)

    private typealias Copy = WatchmanSettingsCopy

    /// A center that has read `results` and the profile.
    private func editingCenter(_ runner: ScriptedWatchmanRunner) async -> WatchmanCenter {
        let center = WatchmanCenter(runner: runner)
        await center.refresh()
        return center
    }

    func testRefreshReadsTheLearnedWorkbenchesProfiles() async {
        let runner = ScriptedWatchmanRunner(status: Fixtures.results)
        let center = await editingCenter(runner)
        XCTAssertEqual(runner.invocations, [
            ["watchman", "status", "--json"],
            ["watchman", "profile", "--workbench", "1", "--json"]
        ])
        XCTAssertEqual(center.editing.profiles[1]?.categories.map(\.key), ["design", "ux_text"])
        XCTAssertEqual(center.editing.profiles[1]?.categories.first?.lines.count, 3)
    }

    /// A workbench Watchman has not learned has no profile to read.
    func testRefreshSkipsWorkbenchesNotLearned() async {
        let runner = ScriptedWatchmanRunner(status: Fixtures.notLearned)
        let center = await editingCenter(runner)
        XCTAssertFalse(runner.invocations.contains { $0.dropFirst().first == "profile" })
        XCTAssertTrue(center.editing.profiles.isEmpty)
    }

    func testEditProfileWritesTempFileAndCallsSet() async throws {
        let runner = ScriptedWatchmanRunner(status: Fixtures.results)
        let center = await editingCenter(runner)
        let saved = await center.saveProfile(workbench: 1, key: "design", text: "  Keep it simple.\n\nOne rule per line.  \n")
        XCTAssertTrue(saved)
        let set = try XCTUnwrap(runner.invocations.first { $0.starts(with: ["watchman", "profile", "set"]) })
        XCTAssertEqual(Array(set.prefix(8)),
                       ["watchman", "profile", "set", "--workbench", "1", "--key", "design", "--text-file"])
        XCTAssertEqual(runner.textFileContents, ["Keep it simple.\nOne rule per line."])
        let path = try XCTUnwrap(runner.textFilePaths.first)
        XCTAssertFalse(FileManager.default.fileExists(atPath: path), "the temporary file is removed after the call")
        // The profile is read again after the write.
        XCTAssertEqual(runner.invocations.last, ["watchman", "profile", "--workbench", "1", "--json"])
        XCTAssertNil(center.editing.errors[.profile(workbench: 1, key: "design")])
        XCTAssertTrue(center.editing.saving.isEmpty)
    }

    func testEditProfileRejectsAnEmptyOrTooLongTextBeforeTheCLI() async {
        let runner = ScriptedWatchmanRunner(status: Fixtures.results)
        let center = await editingCenter(runner)
        let slot = WatchmanEditSlot.profile(workbench: 1, key: "design")
        let empty = await center.saveProfile(workbench: 1, key: "design", text: " \n  \n")
        XCTAssertFalse(empty)
        XCTAssertEqual(center.editing.errors[slot], Copy.profileEmptyText)
        let long = (1...21).map { "rule \($0)" }.joined(separator: "\n")
        let tooLong = await center.saveProfile(workbench: 1, key: "design", text: long)
        XCTAssertFalse(tooLong)
        XCTAssertEqual(center.editing.errors[slot], Copy.profileTooLong(lines: 21))
        XCTAssertFalse(runner.invocations.contains { $0.starts(with: ["watchman", "profile", "set"]) })
    }

    func testUnpinCallsUnpin() async {
        let runner = ScriptedWatchmanRunner(status: Fixtures.results)
        let center = await editingCenter(runner)
        await center.unpin(workbench: 1, key: "design")
        XCTAssertTrue(runner.invocations.contains(["watchman", "profile", "unpin", "--workbench", "1", "--key", "design"]))
        XCTAssertEqual(runner.invocations.last, ["watchman", "profile", "--workbench", "1", "--json"])
    }

    func testCLIErrorShownInline() async {
        let runner = ScriptedWatchmanRunner(status: Fixtures.results)
        let center = await editingCenter(runner)
        let profileSlot = WatchmanEditSlot.profile(workbench: 1, key: "design")
        runner.setEditResult(CLICapturedResult(stdout: Data(), exitCode: 1, stderr: "refused under an AI agent\nmore"))
        let saved = await center.saveProfile(workbench: 1, key: "design", text: "One rule.")
        XCTAssertFalse(saved)
        XCTAssertEqual(center.editing.errors[profileSlot], Copy.saveFailed("refused under an AI agent"))
        // The profile is not reread after a refused write.
        XCTAssertEqual(runner.invocations.last?.prefix(3), ["watchman", "profile", "set"])
        await center.unpin(workbench: 1, key: "design")
        XCTAssertEqual(center.editing.errors[profileSlot], Copy.unpinFailed("refused under an AI agent"))
        XCTAssertTrue(center.editing.saving.isEmpty)

        center.clearError(profileSlot)
        XCTAssertNil(center.editing.errors[profileSlot])
    }

    /// No watchtower binary: the edit says so in its line and keeps what was read.
    func testCLIMissingShownInline() async {
        let runner = ScriptedWatchmanRunner(status: Fixtures.results)
        let center = await editingCenter(runner)
        runner.failEdit(CLIRunnerError.binaryNotFound)
        let saved = await center.saveProfile(workbench: 1, key: "design", text: "One rule.")
        XCTAssertFalse(saved)
        XCTAssertEqual(center.editing.errors[.profile(workbench: 1, key: "design")],
                       Copy.saveFailed(SessionReportCenter.errorLine(CLIRunnerError.binaryNotFound)))
        XCTAssertEqual(center.editing.profiles[1]?.categories.count, 2)
    }

    /// A read that fails keeps the last profile and shows a line;
    /// the next read clears it.
    func testFailedEditingReadsShowTheirLines() async {
        let runner = ScriptedWatchmanRunner(status: Fixtures.results)
        let center = await editingCenter(runner)
        runner.failRead("profile", CLIRunnerError.nonZeroExit(code: 1, stderr: "database is locked"))
        await center.refresh()
        XCTAssertEqual(center.editing.profileReadErrors[1], "database is locked")
        XCTAssertNotNil(center.editing.profiles[1])

        runner.failRead("profile", nil)
        await center.refresh()
        XCTAssertNil(center.editing.profileReadErrors[1])
    }

    /// After a relaunch a new center has nothing in memory: it reads the
    /// pinned texts back from the CLI.
    func testRelaunchReadsTheEditsBackFromTheCLI() async {
        let runner = ScriptedWatchmanRunner(status: Fixtures.results)
        let first = await editingCenter(runner)
        await first.saveProfile(workbench: 1, key: "design", text: "One rule.")

        let relaunched = WatchmanCenter(runner: runner)
        XCTAssertTrue(relaunched.editing.profiles.isEmpty)
        await relaunched.watch()
        XCTAssertEqual(relaunched.editing.profiles[1]?.categories.first?.pinned, true)
    }

    /// The profile JSON's empty shape (a nil Go slice would be null).
    func testEmptyProfileAndNullSlicesDecode() throws {
        let empty = try JSONDecoder().decode(WatchmanProfile.self, from: Data(Fixtures.profileEmpty.utf8))
        XCTAssertTrue(empty.categories.isEmpty)
        let null = try JSONDecoder().decode(WatchmanProfile.self, from: Data(#"{"workbench":1,"profiles":null}"#.utf8))
        XCTAssertTrue(null.entries.isEmpty)
    }

    /// **Retry** after a failed status read also reads the profiles.
    func testRetryAfterAFailedReadAlsoReadsTheEdits() async {
        let runner = ScriptedWatchmanRunner(status: Fixtures.results)
        runner.failStatus(CLIRunnerError.nonZeroExit(code: 1, stderr: "database is locked"))
        let center = WatchmanCenter(runner: runner)
        await center.refresh()
        XCTAssertEqual(center.state, .readFailed("database is locked"))
        XCTAssertTrue(center.editing.profiles.isEmpty)

        runner.setStatus(Fixtures.results)
        await center.refresh()
        XCTAssertEqual(center.state, .results(Fixtures.status(Fixtures.results)))
        XCTAssertNotNil(center.editing.profiles[1])
    }

    /// A workbench that turns learned while the center polls has its profile
    /// read at once, and only once.
    func testProfileIsReadWhenAWorkbenchTurnsLearnedWhilePolling() async {
        let runner = ScriptedWatchmanRunner(status: Fixtures.learning)
        let center = WatchmanCenter(runner: runner)
        await center.refresh()
        XCTAssertNil(center.editing.profiles[1])
        runner.setStatus(Fixtures.running)
        await center.load()
        XCTAssertTrue(center.needsPolling)
        XCTAssertNotNil(center.editing.profiles[1])
        XCTAssertFalse(center.editing.isLoadingProfile(1))
        await center.load()
        let profileReads = runner.invocations.filter { $0.dropFirst().first == "profile" }
        XCTAssertEqual(profileReads.count, 1)
    }

    func testProfileIsLoadingUntilItsFirstReadEnds() {
        var data = WatchmanEditingData()
        XCTAssertTrue(data.isLoadingProfile(1))
        data.profileReadErrors[1] = "database is locked"
        XCTAssertFalse(data.isLoadingProfile(1))
    }

    /// A cancelled profile read leaves the workbench unread: the next status
    /// read retries it instead of showing "Reading…" for good.
    func testCancelledProfileReadIsRetried() async {
        let runner = ScriptedWatchmanRunner(status: Fixtures.running)
        runner.failRead("profile", CancellationError())
        let center = WatchmanCenter(runner: runner)
        await center.refresh()
        XCTAssertTrue(center.editing.isLoadingProfile(1))
        XCTAssertNil(center.editing.profileReadErrors[1])

        runner.failRead("profile", nil)
        await center.load()
        XCTAssertNotNil(center.editing.profiles[1])
        XCTAssertFalse(center.editing.isLoadingProfile(1))
        await center.load()
        XCTAssertEqual(runner.invocations.filter { $0.dropFirst().first == "profile" }.count, 2)
    }

    /// Opening the section again while the status read fails still rereads the
    /// profiles of the workbenches the last status showed learned.
    func testRefreshWithAFailedStatusReadStillReadsProfiles() async {
        let runner = ScriptedWatchmanRunner(status: Fixtures.results)
        let center = await editingCenter(runner)
        runner.failStatus(CLIRunnerError.nonZeroExit(code: 1, stderr: "database is locked"))
        runner.setProfile(Fixtures.profileEmpty)
        await center.refresh()
        XCTAssertEqual(center.readError, "database is locked")
        XCTAssertEqual(center.editing.profiles[1]?.categories, [])
    }

    /// A profile read a newer one overtook does not count as read: the
    /// next status read reads the profile again.
    func testSupersededProfileReadDoesNotMarkTheWorkbenchRead() async {
        let runner = ScriptedWatchmanRunner(status: Fixtures.results)
        let gate = runner.holdNextRead("profile")
        defer { gate.release() }
        let center = WatchmanCenter(runner: runner)
        let first = Task { await center.refresh() }
        await runner.untilHeld("profile")
        // A save rereads the profile and publishes first.
        let saved = await center.saveProfile(workbench: 1, key: "design", text: "One rule.")
        XCTAssertTrue(saved)
        gate.release()
        await first.value
        let reads = { runner.invocations.filter { $0.dropFirst().first == "profile" && $0.count == 5 }.count }
        XCTAssertEqual(reads(), 2)
        await center.load()
        XCTAssertEqual(reads(), 3)
        await center.load()
        XCTAssertEqual(reads(), 3)
    }

    /// A profile read started before a `refresh()` does not mark the
    /// workbench read for the refresh: the refresh reads it again.
    func testProfileReadFromBeforeARefreshDoesNotCountForIt() async {
        let runner = ScriptedWatchmanRunner(status: Fixtures.results)
        let profileGate = runner.holdNextRead("profile")
        defer { profileGate.release() }
        let center = WatchmanCenter(runner: runner)
        let first = Task { await center.load() }
        await runner.untilHeld("profile")
        let statusGate = runner.holdNextRead("status")
        defer { statusGate.release() }
        let second = Task { await center.refresh() }
        await runner.untilHeld("status")
        profileGate.release()
        await first.value
        statusGate.release()
        await second.value
        XCTAssertEqual(runner.invocations.filter { $0.dropFirst().first == "profile" }.count, 2)
    }

    /// A status reply with ok == false is a failed read: the profiles of the
    /// last status are still read.
    func testNotOKStatusReplyStillReadsProfiles() async {
        let runner = ScriptedWatchmanRunner(status: Fixtures.results)
        let center = await editingCenter(runner)
        runner.setStatus(#"{"ok": false, "error": "database is locked", "workbenches": []}"#)
        runner.setProfile(Fixtures.profileEmpty)
        await center.refresh()
        XCTAssertEqual(center.readError, "database is locked")
        XCTAssertEqual(center.editing.profiles[1]?.categories, [])
    }

    // MARK: - Project goal (#2707)

    /// Each workbench's goal is read from the database on a refresh; a
    /// failed read shows its line and leaves no field to clear unseen.
    func testRefreshReadsEachWorkbenchGoal() async {
        let runner = ScriptedWatchmanRunner(status: Fixtures.results)
        let center = WatchmanCenter(runner: runner)
        center.readGoal = { "goal of \($0)" }
        await center.refresh()
        XCTAssertEqual(center.editing.goals, [1: "goal of 1"])
        XCTAssertTrue(center.editing.goalReadErrors.isEmpty)

        let failing = WatchmanCenter(runner: runner)
        failing.readGoal = { _ in throw CLIRunnerError.binaryNotFound }
        await failing.refresh()
        XCTAssertNil(failing.editing.goals[1])
        XCTAssertNotNil(failing.editing.goalReadErrors[1])
    }

    /// A database with workbench 1 and its goal, wired as AppState wires
    /// the section's goal: reads and the compare-and-set Save (#2727 §6).
    private func goalStore(_ center: WatchmanCenter, goal: String?) throws -> DatabaseQueue {
        let queue = try TestDatabase.create()
        try queue.write { db in
            try db.execute(sql: "INSERT INTO projects (id, name, folder_path) VALUES (1, 'acme', '/tmp/acme')")
            if let goal {
                try db.execute(sql: """
                    INSERT INTO watchman_instructions (scope, ref_id, text, updated_at)
                    VALUES ('workbench', 1, ?, '2026-12-08T01:00:00Z')
                    """, arguments: [goal])
            }
        }
        center.readGoal = { id in try await queue.read { try WatchmanInstructionQueries.workbenchText($0, workbenchID: id) } }
        center.writeGoal = { save in
            try await queue.write {
                try WatchmanInstructionQueries.saveWorkbenchText(
                    $0, workbenchID: save.workbench, loaded: save.loaded, text: save.text, now: Date())
            }
        }
        return queue
    }

    /// Save writes the goal through the database (no CLI) and keeps the
    /// text as stored (trimmed), with the time it was saved.
    func testSaveGoalStoresTheTrimmedText() async throws {
        let runner = ScriptedWatchmanRunner(status: Fixtures.results)
        let center = WatchmanCenter(runner: runner)
        let queue = try goalStore(center, goal: nil)
        await center.refresh()
        let invocations = runner.invocations
        let saved = await center.saveGoal(WatchmanGoalSave(workbench: 1, loaded: "", text: "  Finish the ticket.\n"))
        XCTAssertEqual(saved, .saved)
        XCTAssertEqual(runner.invocations, invocations, "the Save runs no CLI")
        let stored = try await queue.read { try WatchmanInstructionQueries.workbenchText($0, workbenchID: 1) }
        XCTAssertEqual(stored, "Finish the ticket.")
        XCTAssertEqual(center.editing.goals[1], "Finish the ticket.")
        XCTAssertNotNil(center.editing.goalSavedAt[1])
        XCTAssertNil(center.editing.errors[.goal(workbench: 1)])
        XCTAssertTrue(center.editing.saving.isEmpty)
    }

    /// A failed write keeps its line and the stored goal as it was.
    func testSaveGoalFailureShowsTheError() async {
        let runner = ScriptedWatchmanRunner(status: Fixtures.results)
        let center = WatchmanCenter(runner: runner)
        center.readGoal = { _ in "the stored goal" }
        center.writeGoal = { _ in throw CLIRunnerError.nonZeroExit(code: 1, stderr: "database is locked") }
        await center.refresh()
        let saved = await center.saveGoal(WatchmanGoalSave(workbench: 1, loaded: "the stored goal", text: "a new goal"))
        XCTAssertEqual(saved, .failed)
        XCTAssertEqual(center.editing.errors[.goal(workbench: 1)], Copy.saveFailed("database is locked"))
        XCTAssertEqual(center.editing.goals[1], "the stored goal")
        XCTAssertNil(center.editing.goalSavedAt[1])
        XCTAssertTrue(center.editing.saving.isEmpty)

        let unwired = WatchmanCenter(runner: runner)
        let refused = await unwired.saveGoal(WatchmanGoalSave(workbench: 1, loaded: "", text: "x"))
        XCTAssertEqual(refused, .failed)
        XCTAssertEqual(unwired.editing.errors[.goal(workbench: 1)], Copy.saveFailed(WatchmanCenter.goalStoreMissing))
    }

    /// A goal over the cap is kept as stored: trimmed, clipped to 2000.
    func testSaveGoalKeepsTheClippedGoal() async throws {
        let runner = ScriptedWatchmanRunner(status: Fixtures.results)
        let center = WatchmanCenter(runner: runner)
        _ = try goalStore(center, goal: nil)
        await center.refresh()
        let long = String(repeating: "g", count: 2500)
        let clipped = String(repeating: "g", count: 2000)
        let saved = await center.saveGoal(WatchmanGoalSave(workbench: 1, loaded: "", text: "  " + long + "\n"))
        XCTAssertEqual(saved, .saved)
        XCTAssertEqual(center.editing.goals[1], clipped)
    }

    /// #2727 §6: a goal changed since the field loaded it (a merge appended
    /// to it) is not overwritten; the banner offers Reload, which shows the
    /// saved goal. A Save then started from it writes.
    func testSaveOverAChangedGoalShowsTheBannerAndReloadShowsTheGoal() async throws {
        let runner = ScriptedWatchmanRunner(status: Fixtures.results)
        let center = WatchmanCenter(runner: runner)
        let queue = try goalStore(center, goal: "the goal")
        await center.refresh()
        let merged = "the goal\n\nFrom workbench tools:\nthe tools goal"
        try await queue.write { db in
            try db.execute(sql: "UPDATE watchman_instructions SET text = ? WHERE scope = 'workbench' AND ref_id = 1",
                           arguments: [merged])
        }
        let saved = await center.saveGoal(WatchmanGoalSave(workbench: 1, loaded: "the goal", text: "my edit"))
        XCTAssertEqual(saved, .refused(.changed))
        XCTAssertNil(center.editing.errors[.goal(workbench: 1)])
        XCTAssertNil(center.editing.goalSavedAt[1])
        let kept = try await queue.read { try WatchmanInstructionQueries.workbenchText($0, workbenchID: 1) }
        XCTAssertEqual(kept, merged)

        let reloaded = await center.reloadGoal(workbench: 1)
        XCTAssertTrue(reloaded)
        XCTAssertEqual(center.editing.goals[1], merged)
        XCTAssertTrue(center.editing.saving.isEmpty)

        let again = await center.saveGoal(WatchmanGoalSave(workbench: 1, loaded: merged, text: "my edit"))
        XCTAssertEqual(again, .saved)
        XCTAssertEqual(center.editing.goals[1], "my edit")
    }

    /// #2727 §6: a Save for a workbench merged away writes nothing and shows
    /// the "merged or deleted" banner, with no Reload.
    func testSaveForAMergedWorkbenchShowsTheBanner() async throws {
        let runner = ScriptedWatchmanRunner(status: Fixtures.results)
        let center = WatchmanCenter(runner: runner)
        let queue = try goalStore(center, goal: "the goal")
        await center.refresh()
        try await queue.write { db in
            try db.execute(sql: "DELETE FROM watchman_instructions")
            try db.execute(sql: "DELETE FROM projects WHERE id = 1")
        }
        let saved = await center.saveGoal(WatchmanGoalSave(workbench: 1, loaded: "the goal", text: "my edit"))
        XCTAssertEqual(saved, .refused(.benchGone))
        XCTAssertFalse(WatchmanGoalRefusal.benchGone.offersReload)
        let rows = try await queue.read { try Int.fetchOne($0, sql: "SELECT COUNT(*) FROM watchman_instructions") }
        XCTAssertEqual(rows, 0)
    }

    /// #2727 fix round 1: a text Go's `watchman instruct` refuses — over its
    /// 64 KiB, or with a NUL — is refused here too with nothing written, and
    /// its banner offers no Reload; the stored goal stays.
    func testSaveGoalRefusesWhatGoRefuses() async throws {
        let runner = ScriptedWatchmanRunner(status: Fixtures.results)
        let center = WatchmanCenter(runner: runner)
        let queue = try goalStore(center, goal: "the goal")
        await center.refresh()
        let big = String(repeating: " ", count: WatchmanArmingCopy.instructionMaxBytes) + "tail"
        let tooLarge = await center.saveGoal(WatchmanGoalSave(workbench: 1, loaded: "the goal", text: big))
        XCTAssertEqual(tooLarge, .refused(.tooLarge))
        let nul = await center.saveGoal(WatchmanGoalSave(workbench: 1, loaded: "the goal", text: "cut\u{0}here"))
        XCTAssertEqual(nul, .refused(.containsNUL))
        XCTAssertFalse(WatchmanGoalRefusal.tooLarge.offersReload)
        XCTAssertFalse(WatchmanGoalRefusal.containsNUL.offersReload)
        let kept = try await queue.read { try WatchmanInstructionQueries.workbenchText($0, workbenchID: 1) }
        XCTAssertEqual(kept, "the goal")
        XCTAssertEqual(center.editing.goals[1], "the goal")
        XCTAssertNil(center.editing.goalSavedAt[1])
    }

    /// #2727 fix round 1: the goal's controls are disabled while Reload
    /// reads (the field drops its draft once read, so nothing may be typed
    /// meanwhile), and a Save pressed during the read does nothing.
    func testReloadGoalDisablesTheGoalWhileItReads() async {
        let runner = ScriptedWatchmanRunner(status: Fixtures.results)
        let center = WatchmanCenter(runner: runner)
        center.readGoal = { _ in "the goal" }
        await center.refresh()
        let entered = AsyncGate()
        let gate = AsyncGate()
        center.readGoal = { _ in
            entered.release()
            await gate.wait()
            return "the merged goal"
        }
        center.writeGoal = { .saved($0.text) }
        let reload = Task { await center.reloadGoal(workbench: 1) }
        await entered.wait()
        XCTAssertTrue(center.editing.saving.contains(.goal(workbench: 1)))
        let saved = await center.saveGoal(WatchmanGoalSave(workbench: 1, loaded: "the goal", text: "typed"))
        XCTAssertEqual(saved, .failed, "no Save while the goal reloads")
        gate.release()
        let reloaded = await reload.value
        XCTAssertTrue(reloaded)
        XCTAssertEqual(center.editing.goals[1], "the merged goal")
        XCTAssertTrue(center.editing.saving.isEmpty)
    }

    /// A goal read that started before a save and ends after it writes
    /// neither the old goal nor a read error over the saved one.
    func testGoalReadStartedBeforeASaveDoesNotOverwriteIt() async {
        let runner = ScriptedWatchmanRunner(status: Fixtures.results)
        let center = WatchmanCenter(runner: runner)
        let entered = AsyncGate()
        let gate = AsyncGate()
        center.readGoal = { _ in
            entered.release()
            await gate.wait()
            return "the old goal"
        }
        let refresh = Task { await center.refresh() }
        await entered.wait()
        center.writeGoal = { .saved($0.text) }
        let saved = await center.saveGoal(WatchmanGoalSave(workbench: 1, loaded: "", text: "the new goal"))
        XCTAssertEqual(saved, .saved)
        gate.release()
        await refresh.value
        XCTAssertEqual(center.editing.goals[1], "the new goal")
        XCTAssertNil(center.editing.goalReadErrors[1])

        // A stale failing read is dropped the same way.
        let gate2 = AsyncGate()
        let entered2 = AsyncGate()
        center.readGoal = { _ in
            entered2.release()
            await gate2.wait()
            throw CLIRunnerError.binaryNotFound
        }
        let refresh2 = Task { await center.refresh() }
        await entered2.wait()
        _ = await center.saveGoal(WatchmanGoalSave(workbench: 1, loaded: "the new goal", text: "the newer goal"))
        gate2.release()
        await refresh2.value
        XCTAssertEqual(center.editing.goals[1], "the newer goal")
        XCTAssertNil(center.editing.goalReadErrors[1])
    }

    /// A refresh cancelled while its status read waits (the view's task
    /// restarted) reaches the goal read after its replacement started one:
    /// it neither reads nor moves the read generation, so the replacement's
    /// goal is published.
    func testCancelledRefreshDoesNotHideTheNewReadsGoal() async {
        let runner = ScriptedWatchmanRunner(status: Fixtures.results)
        let center = WatchmanCenter(runner: runner)
        let entered = AsyncGate()
        let gate = AsyncGate()
        center.readGoal = { _ in
            if Task.isCancelled { throw CancellationError() }
            entered.release()
            await gate.wait()
            return "the goal"
        }
        let held = runner.holdNextRead("status")
        let old = Task { await center.refresh() }
        await runner.untilHeld("status")
        old.cancel()
        let new = Task { await center.refresh() }
        await entered.wait()
        held.release()
        await old.value
        gate.release()
        await new.value
        XCTAssertEqual(center.editing.goals[1], "the goal")
        XCTAssertNil(center.editing.goalReadErrors[1])
    }

    /// Another process (the CLI, the daemon) arms the session and takes it
    /// back: the next reread flips its pane and returns it.
    func testArmingObservationFlipsPane() async throws {
        let (pool, path) = try TestDatabase.createPool()
        defer { TestDatabase.cleanup(path: path) }
        let (project, session) = try await pool.write { db -> (Int64, Int64) in
            let project = try TestDatabase.insertWorkbench(db, folder: "/tmp/acme")
            let target = try TestDatabase.insertWorkbenchTarget(db, projectID: project)
            try TestDatabase.insertWatchmanGoal(db, target: target, verdicts: ["open"])
            let session = try TerminalSessionQueries.create(db, .init(
                projectID: project, kind: .claude, title: "one", folderPath: "/tmp/acme",
                agentSessionID: UUID().uuidString.lowercased())).id
            try TestDatabase.setSessionTarget(db, session: session, target: target)
            return (project, session)
        }
        let defaults = try XCTUnwrap(UserDefaults(suiteName: "WatchmanCenterTests-\(UUID().uuidString)"))
        let vm = WorkbenchesViewModel(dbPool: pool, cli: nil, defaults: defaults)
        let time = StepSleep()
        let center = WatchmanCenter(runner: ScriptedWatchmanRunner(status: Fixtures.results)) { try await time.sleep($0) }
        vm.watchman = center
        var layout = WorkspaceLayout.default
        layout.show(.sessionChat(session))
        vm.setLayout(layout, projectID: project)
        center.observeArming(pool: pool)
        await untilObserved { center.armings != nil }
        XCTAssertEqual(vm.layout(projectID: project).primary, .sessionChat(session))

        // A connection of its own: the app's observation does not see it.
        let other = try DatabaseQueue(path: path)
        try await other.write { try TestDatabase.armWatchman($0, "session", session) }
        await time.pass(WatchmanCenter.armingInterval)
        await untilObserved { vm.layout(projectID: project).primary == .sessionWatchman(session) }

        try await other.write { try $0.execute(sql: "DELETE FROM watchman_arming") }
        await time.pass(WatchmanCenter.armingInterval)
        await untilObserved { vm.layout(projectID: project).primary == .sessionChat(session) }
    }

    /// Another process hands the parent over: its sub-session's terminal stays on screen with its mode switch, and the
    /// ask drawer asks for no Take back of it. The parent finishes: the sub-session's pane becomes the view.
    func testACoveredSubSessionKeepsItsPaneUntilItTakesTheView() async throws {
        let (pool, path) = try TestDatabase.createPool()
        defer { TestDatabase.cleanup(path: path) }
        let (project, target, sessions) = try await pool.write { db -> (Int64, Int64, [Int64]) in
            let project = try TestDatabase.insertWorkbench(db, folder: "/tmp/acme")
            let target = try TestDatabase.insertWorkbenchTarget(db, projectID: project)
            try TestDatabase.insertWatchmanGoal(db, target: target, verdicts: ["open"])
            let sessions = try ["main", "sub"].map { title in
                let id = try TerminalSessionQueries.create(db, .init(
                    projectID: project, kind: .claude, title: title, folderPath: "/tmp/acme",
                    agentSessionID: UUID().uuidString.lowercased())).id
                try TestDatabase.setSessionTarget(db, session: id, target: target)
                return id
            }
            try db.execute(sql: "UPDATE terminal_sessions SET parent_session_id = ? WHERE id = ?", arguments: [sessions[0], sessions[1]])
            return (project, target, sessions)
        }
        let (main, sub) = (sessions[0], sessions[1])
        let defaults = try XCTUnwrap(UserDefaults(suiteName: "WatchmanCenterTests-\(UUID().uuidString)"))
        let vm = WorkbenchesViewModel(dbPool: pool, cli: nil, defaults: defaults)
        let time = StepSleep()
        let center = WatchmanCenter(runner: ScriptedWatchmanRunner(status: Fixtures.results)) { try await time.sleep($0) }
        vm.watchman = center
        var layout = WorkspaceLayout.default
        layout.show(.session(sub))
        vm.setLayout(layout, projectID: project)
        center.observeArming(pool: pool)
        await untilObserved { center.armings != nil }
        XCTAssertNil(vm.asks.heldState(sub))

        let other = try DatabaseQueue(path: path)
        try await other.write { try TestDatabase.armWatchman($0, "target", target) }
        await time.pass(WatchmanCenter.armingInterval)
        await untilObserved { center.armedState(sessionID: sub).isArmed }
        XCTAssertEqual(center.heldSessions, [main])
        XCTAssertEqual(vm.layout(projectID: project).primary, .session(sub))
        XCTAssertFalse(vm.layout(projectID: project).isWithWatchman(sub))
        XCTAssertNil(vm.asks.heldState(sub), "its terminal is open to the owner")
        XCTAssertNotNil(vm.asks.heldState(main))

        try await other.write {
            try $0.execute(sql: "UPDATE terminal_sessions SET finished_at = '2026-12-09T03:00:00Z' WHERE id = ?", arguments: [main])
        }
        await time.pass(WatchmanCenter.armingInterval)
        await untilObserved { vm.layout(projectID: project).primary == .sessionWatchman(sub) }
        XCTAssertNil(vm.asks.heldState(main), "finished: its terminal is the owner's")
        XCTAssertNotNil(vm.asks.heldState(sub))
    }

    /// The view moves between two live sessions: the second one is bound to the goal's target, where nothing but the
    /// umbrella changes, then the owner hands over the first. The goal keeps one view on screen, and the layout is saved.
    func testTheLayoutIsSavedWhenTheUmbrellaMovesBetweenLiveSessions() async throws {
        let (pool, path) = try TestDatabase.createPool()
        defer { TestDatabase.cleanup(path: path) }
        let (project, goal, sessions) = try await pool.write { db -> (Int64, Int64, [Int64]) in
            let project = try TestDatabase.insertWorkbench(db, folder: "/tmp/acme")
            let goal = try TestDatabase.insertWorkbenchTarget(db, projectID: project)
            let task = try TestDatabase.insertWorkbenchTarget(db, projectID: project, parentID: goal)
            try TestDatabase.insertWatchmanGoal(db, target: goal, verdicts: ["open"])
            let sessions = try [task, task].map { target in
                let id = try TerminalSessionQueries.create(db, .init(
                    projectID: project, kind: .claude, title: "one", folderPath: "/tmp/acme",
                    agentSessionID: UUID().uuidString.lowercased())).id
                try TestDatabase.setSessionTarget(db, session: id, target: target)
                return id
            }
            return (project, goal, sessions)
        }
        let (first, second) = (sessions[0], sessions[1])
        let defaults = try XCTUnwrap(UserDefaults(suiteName: "WatchmanCenterTests-\(UUID().uuidString)"))
        let vm = WorkbenchesViewModel(dbPool: pool, cli: nil, defaults: defaults)
        let time = StepSleep()
        let center = WatchmanCenter(runner: ScriptedWatchmanRunner(status: Fixtures.results)) { try await time.sleep($0) }
        vm.watchman = center
        var layout = WorkspaceLayout.default
        layout.show(.session(first))
        layout.split(with: .session(second))
        vm.setLayout(layout, projectID: project)
        func saved() -> [WorkspacePane] {
            WorkspaceLayout.decode(defaults.data(forKey: WorkspaceLayout.key(workbenchID: project))).visiblePanes
        }
        center.observeArming(pool: pool)
        await untilObserved { center.armings != nil }

        let other = try DatabaseQueue(path: path)
        try await other.write { try TestDatabase.armWatchman($0, "target", goal) }
        await time.pass(WatchmanCenter.armingInterval)
        await untilObserved { center.heldSessions == [first] }
        XCTAssertEqual(saved(), [.sessionWatchman(first), .session(second)])

        try await other.write { try TestDatabase.setSessionTarget($0, session: second, target: goal) }
        await time.pass(WatchmanCenter.armingInterval)
        await untilObserved { center.heldSessions == [second] }
        XCTAssertTrue(center.armedState(sessionID: first).isArmed)
        XCTAssertEqual(saved(), [.sessionWatchman(second)], "bound to the goal's target: the view and the terminal are one")

        try await other.write { try TestDatabase.armWatchman($0, "session", first) }
        await time.pass(WatchmanCenter.armingInterval)
        await untilObserved { center.heldSessions == [first] }
        XCTAssertEqual(saved(), [.sessionWatchman(first)], "handed over itself")
    }

    /// Handed over with the terminal on screen, then the goal is reached: the Watchman view stays with its report,
    /// in this run and after a restart — the conversion is saved, not made only on read.
    func testReachedGoalKeepsTheWatchmanViewAcrossARestart() async throws {
        let (pool, path) = try TestDatabase.createPool()
        defer { TestDatabase.cleanup(path: path) }
        let (project, target, session) = try await pool.write { db -> (Int64, Int64, Int64) in
            let project = try TestDatabase.insertWorkbench(db, folder: "/tmp/acme")
            let target = try TestDatabase.insertWorkbenchTarget(db, projectID: project)
            try TestDatabase.insertWatchmanGoal(db, target: target, verdicts: ["open"])
            let session = try TerminalSessionQueries.create(db, .init(
                projectID: project, kind: .claude, title: "one", folderPath: "/tmp/acme",
                agentSessionID: UUID().uuidString.lowercased())).id
            try TestDatabase.setSessionTarget(db, session: session, target: target)
            return (project, target, session)
        }
        let defaults = try XCTUnwrap(UserDefaults(suiteName: "WatchmanCenterTests-\(UUID().uuidString)"))
        let vm = WorkbenchesViewModel(dbPool: pool, cli: nil, defaults: defaults)
        let time = StepSleep()
        let center = WatchmanCenter(runner: ScriptedWatchmanRunner(status: Fixtures.results)) { try await time.sleep($0) }
        vm.watchman = center
        var layout = WorkspaceLayout.default
        layout.show(.session(session))
        vm.setLayout(layout, projectID: project)
        center.observeArming(pool: pool)
        await untilObserved { center.armings != nil }

        let other = try DatabaseQueue(path: path)
        try await other.write { try TestDatabase.armWatchman($0, "session", session) }
        await time.pass(WatchmanCenter.armingInterval)
        await untilObserved { center.heldSessions == [session] }
        // The daemon reaches the goal: it stamps it and drops the arming rows in one transaction.
        try await other.write { db in
            try db.execute(sql: "UPDATE watchman_goals SET reached_at = '2026-12-10T16:05:00Z' WHERE target_id = ?",
                           arguments: [target])
            try db.execute(sql: "DELETE FROM watchman_arming")
        }
        await time.pass(WatchmanCenter.armingInterval)
        await untilObserved { center.reachedSessions == [session] && center.heldSessions?.isEmpty == true }
        XCTAssertEqual(vm.layout(projectID: project).primary, .sessionWatchman(session), "the report stays on screen")

        let restarted = WorkbenchesViewModel(dbPool: pool, cli: nil, defaults: defaults)
        let fresh = WatchmanCenter(runner: ScriptedWatchmanRunner(status: Fixtures.results)) { try await time.sleep($0) }
        restarted.watchman = fresh
        fresh.observeArming(pool: pool)
        await untilObserved { fresh.armings != nil }
        XCTAssertEqual(restarted.layout(projectID: project).primary, .sessionWatchman(session), "and after a restart")
        withExtendedLifetime((center, fresh)) {}
    }

    /// The terminal and Workchat side by side are handed over, the app restarts, Take back: the split comes back
    /// as it was — the saved Watchman view keeps what it replaced, and the remembered mode is untouched.
    func testTakeBackAfterARestartRestoresTheSplit() async throws {
        let (pool, path) = try TestDatabase.createPool()
        defer { TestDatabase.cleanup(path: path) }
        let (project, session) = try await pool.write { db -> (Int64, Int64) in
            let project = try TestDatabase.insertWorkbench(db, folder: "/tmp/acme")
            let target = try TestDatabase.insertWorkbenchTarget(db, projectID: project)
            try TestDatabase.insertWatchmanGoal(db, target: target, verdicts: ["open"])
            let session = try TerminalSessionQueries.create(db, .init(
                projectID: project, kind: .claude, title: "one", folderPath: "/tmp/acme",
                agentSessionID: UUID().uuidString.lowercased())).id
            try TestDatabase.setSessionTarget(db, session: session, target: target)
            return (project, session)
        }
        let defaults = try XCTUnwrap(UserDefaults(suiteName: "WatchmanCenterTests-\(UUID().uuidString)"))
        let vm = WorkbenchesViewModel(dbPool: pool, cli: nil, defaults: defaults)
        let time = StepSleep()
        let center = WatchmanCenter(runner: ScriptedWatchmanRunner(status: Fixtures.results)) { try await time.sleep($0) }
        vm.watchman = center
        var layout = WorkspaceLayout.default
        layout.show(.session(session))
        layout.split(with: .sessionChat(session))
        vm.setLayout(layout, projectID: project)
        center.observeArming(pool: pool)
        await untilObserved { center.armings != nil }

        let other = try DatabaseQueue(path: path)
        try await other.write { try TestDatabase.armWatchman($0, "session", session) }
        await time.pass(WatchmanCenter.armingInterval)
        await untilObserved { vm.layout(projectID: project).visiblePanes == [.sessionWatchman(session)] }

        // The restarted center sleeps on its own clock: a step of the first one's never wakes it.
        let restarted = WorkbenchesViewModel(dbPool: pool, cli: nil, defaults: defaults)
        let freshTime = StepSleep()
        let fresh = WatchmanCenter(runner: ScriptedWatchmanRunner(status: Fixtures.results)) {
            try await freshTime.sleep($0)
        }
        restarted.watchman = fresh
        fresh.observeArming(pool: pool)
        await untilObserved { fresh.armings != nil }
        XCTAssertEqual(restarted.layout(projectID: project).visiblePanes, [.sessionWatchman(session)])

        try await other.write { try $0.execute(sql: "DELETE FROM watchman_arming") }
        await freshTime.pass(WatchmanCenter.armingInterval)
        await untilObserved { fresh.heldSessions?.isEmpty == true }
        let back = restarted.layout(projectID: project)
        XCTAssertEqual(back.visiblePanes, [.session(session), .sessionChat(session)])
        XCTAssertEqual(back.workchatSessions, [])
        withExtendedLifetime((center, fresh)) {}
    }

    /// The database cannot be read for a while: the Watchman view stays as
    /// last read, and the next good read follows the truth again.
    func testAFailedArmingReadKeepsThePaneAndTheNextOneRecovers() async throws {
        let (pool, path) = try TestDatabase.createPool()
        defer { TestDatabase.cleanup(path: path) }
        let session = try await pool.write { db -> Int64 in
            let project = try TestDatabase.insertWorkbench(db, folder: "/tmp/acme")
            let target = try TestDatabase.insertWorkbenchTarget(db, projectID: project)
            try TestDatabase.insertWatchmanGoal(db, target: target, verdicts: ["open"])
            let session = try TerminalSessionQueries.create(db, .init(
                projectID: project, kind: .claude, title: "one", folderPath: "/tmp/acme",
                agentSessionID: UUID().uuidString.lowercased())).id
            try TestDatabase.setSessionTarget(db, session: session, target: target)
            try TestDatabase.armWatchman(db, "session", session)
            return session
        }
        let time = StepSleep()
        let center = WatchmanCenter(runner: ScriptedWatchmanRunner(status: Fixtures.results)) { try await time.sleep($0) }
        center.observeArming(pool: pool)
        await untilObserved { center.heldSessions == [session] }

        let other = try DatabaseQueue(path: path)
        try await other.write { try $0.execute(sql: "ALTER TABLE watchman_arming RENAME TO arming_away") }
        await time.pass(WatchmanCenter.armingInterval)
        await time.untilSleeping(WatchmanCenter.armingInterval)
        XCTAssertTrue(center.armingReadFailed)
        XCTAssertEqual(center.heldSessions, [session])

        try await other.write {
            try $0.execute(sql: "ALTER TABLE arming_away RENAME TO watchman_arming")
            try $0.execute(sql: "DELETE FROM watchman_arming")
        }
        await time.pass(WatchmanCenter.armingInterval)
        await untilObserved { center.heldSessions?.isEmpty == true }
        XCTAssertFalse(center.armingReadFailed)
    }

    /// The section's goal read restarts as it opens (the rows arrive): the
    /// cancelled first read, still running, does not stop the second.
    func testRestartedGoalReadPublishesWhileTheCancelledOneRuns() async {
        let center = WatchmanCenter(runner: ScriptedWatchmanRunner(status: Fixtures.results))
        let entered = AsyncGate()
        let gate = AsyncGate()
        center.readGoal = { _ in
            entered.release()
            await gate.wait()
            return "the old goal"
        }
        let first = Task { await center.loadGoal(workbench: 1) }
        await entered.wait()
        first.cancel()
        center.readGoal = { _ in "the goal" }
        await center.loadGoal(workbench: 1)
        XCTAssertEqual(center.editing.goals[1], "the goal")
        gate.release()
        await first.value
        XCTAssertEqual(center.editing.goals[1], "the goal")
    }

    // MARK: - Project setup (#2730)

    /// The same model on every call, so a running save outlives the view; another
    /// workbench has its own.
    func testSetupKeepsOneModelPerWorkbench() {
        let center = WatchmanCenter(runner: ScriptedWatchmanRunner(status: Fixtures.results))
        let model = center.setup(workbench: 1)
        XCTAssertTrue(center.setup(workbench: 1) === model)
        XCTAssertFalse(center.setup(workbench: 2) === model)
        XCTAssertEqual(center.setup(workbench: 2).workbenchID, 2)
    }

    /// A read before the database is wired says so; the next one, once it
    /// is, reads the rows of its workbench.
    func testSetupReadsThroughTheWiredDatabase() async {
        let center = WatchmanCenter(runner: ScriptedWatchmanRunner(status: Fixtures.results))
        let model = center.setup(workbench: 7)
        await model.load()
        XCTAssertEqual(model.readError, WatchmanSetupCopy.readFailed(WatchmanCenter.goalStoreMissing))
        XCTAssertNil(model.rows)

        center.readProjectRows = { WatchmanProjectRows(name: "acme-\($0)", autoMerge: nil, goal: "", limits: []) }
        await model.load()
        XCTAssertNil(model.readError)
        XCTAssertEqual(model.rows?.name, "acme-7")
    }

    // MARK: - Progress (spec 2026-12-09-watchman-mode §4)

    func testProgressReadsGosReply() async throws {
        let runner = ScriptedWatchmanRunner(status: Fixtures.neverRun)
        runner.gate.release()
        runner.setVerbResult(CLICapturedResult(stdout: Data("""
            {"ok":true,"progress":{"target_id":4,"met":1,"total":3,"merged":0,"tasks":1,"running":1,"rounds_today":0,
            "decisions":0,"corrections":0,"items":null,"timeline":null}}
            """.utf8), exitCode: 0))
        let center = WatchmanCenter(runner: runner)
        let progress = try await center.progress(workbench: 1, session: 42).get()
        XCTAssertEqual(progress.met, 1)
        XCTAssertEqual(runner.invocations.last,
                       ["watchman", "progress", "--workbench", "1", "--session", "42", "--json"])
    }

    /// An inherited goal is read by its target; the root session's activity comes through.
    func testProgressOfAnInheritedGoalPassesItsTarget() async throws {
        let runner = ScriptedWatchmanRunner(status: Fixtures.neverRun)
        runner.gate.release()
        runner.setVerbResult(CLICapturedResult(stdout: Data("""
            {"ok":true,"progress":{"target_id":9,"met":0,"total":1,"merged":0,"tasks":0,"running":1,"rounds_today":0,
            "decisions":0,"corrections":0,"items":[],"timeline":[],"root_session_id":42,"root_now":"Run the tests"}}
            """.utf8), exitCode: 0))
        let center = WatchmanCenter(runner: runner)
        let progress = try await center.progress(workbench: 1, session: 42, target: 9).get()
        XCTAssertEqual(progress.targetID, 9)
        XCTAssertEqual(progress.rootSessionID, 42)
        XCTAssertEqual(progress.rootNow, "Run the tests")
        XCTAssertEqual(runner.invocations.last,
                       ["watchman", "progress", "--workbench", "1", "--session", "42", "--target", "9", "--json"])
    }

    /// The CLI ended half-way: its reply cut off reads as no reply, a line — never the raw command.
    func testProgressCutOffHalfWayIsALine() async {
        let runner = ScriptedWatchmanRunner(status: Fixtures.neverRun)
        runner.gate.release()
        runner.setVerbResult(CLICapturedResult(stdout: Data(#"{"ok":true,"progress":{"target_id":4,"met"#.utf8),
                                               exitCode: 0))
        let center = WatchmanCenter(runner: runner)
        let cut = await center.progress(workbench: 1, session: 42)
        XCTAssertEqual(cut, .failure(.init(line: WatchmanSessionCopy.progressUnreadable)))
    }

    func testProgressRefusedOrFailedIsItsLine() async {
        let runner = ScriptedWatchmanRunner(status: Fixtures.neverRun)
        runner.gate.release()
        runner.setVerbResult(CLICapturedResult(stdout: Data(#"{"ok":false,"error":"session 42 has no goal"}"#.utf8),
                                               exitCode: 1))
        let center = WatchmanCenter(runner: runner)
        let refused = await center.progress(workbench: 1, session: 42)
        XCTAssertEqual(refused, .failure(.init(line: "session 42 has no goal")))
        runner.setVerbResult(CLICapturedResult(stdout: Data(), exitCode: 2, stderr: "database is locked\nmore"))
        let failed = await center.progress(workbench: 1, session: 42)
        XCTAssertEqual(failed, .failure(.init(line: "database is locked")))
    }

    /// A merged task or a met criterion moves the button's count; who has the session did not change, so the panes and
    /// the status are left alone. An arming change reads the status again.
    func testACountChangeIsPublishedWithoutAReload() async throws {
        let (pool, path) = try TestDatabase.createPool()
        defer { TestDatabase.cleanup(path: path) }
        let (target, task, session) = try await pool.write { db -> (Int64, Int64, Int64) in
            let project = try TestDatabase.insertWorkbench(db, folder: "/tmp/acme")
            let target = try TestDatabase.insertWorkbenchTarget(db, projectID: project)
            let task = try TestDatabase.insertWorkbenchTarget(db, projectID: project, parentID: target)
            try TestDatabase.insertWatchmanGoal(db, target: target, verdicts: ["open"])
            let session = try TerminalSessionQueries.create(db, .init(
                projectID: project, kind: .claude, title: "one", folderPath: "/tmp/acme",
                agentSessionID: UUID().uuidString.lowercased())).id
            try TestDatabase.setSessionTarget(db, session: session, target: target)
            try TestDatabase.armWatchman(db, "session", session)
            return (target, task, session)
        }
        let runner = ScriptedWatchmanRunner(status: Fixtures.results)
        let time = StepSleep()
        let center = WatchmanCenter(runner: runner) { try await time.sleep($0) }
        var changes = 0
        center.armingChanged = { _ in changes += 1 }
        let reloads = { runner.invocations.filter { $0.dropFirst().first == "status" }.count }
        center.observeArming(pool: pool)
        await untilObserved { center.armedState(sessionID: session).goal?.tasks == 1 }
        XCTAssertEqual([changes, reloads()], [1, 0], "the first read")

        try await pool.write { try $0.execute(sql: "UPDATE targets SET status = 'done' WHERE id = ?", arguments: [task]) }
        await untilObserved { center.armedState(sessionID: session).goal?.merged == 1 }
        try await pool.write { try $0.execute(sql: "UPDATE watchman_criteria SET verdict = 'met'") }
        await untilObserved { center.armedState(sessionID: session).goal?.met == 1 }
        XCTAssertEqual(changes, 1, "a count is no arming change")

        try await pool.write { try TestDatabase.armWatchman($0, "target", target) }
        await untilObserved { center.armedState(sessionID: session).targets == [target] }
        XCTAssertEqual(changes, 2)
        // A reload of a count would have been queued, and made, before this one.
        await runner.untilCalled("status")
        XCTAssertEqual(reloads(), 1)
        withExtendedLifetime(center) {}
    }
}
