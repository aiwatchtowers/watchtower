import XCTest
@testable import WatchtowerDesktop
import WatchtowerCore

/// A deleted session's background apply in `SessionCleanupCenter` (board
/// #1716, spec 2026-11-10 §1, §4): its exit decides with its `done`, the
/// quit spawns nothing after it, and the slot is freed only once the child
/// was reaped. No subprocess is spawned: the CLI is a scripted streamer.
@MainActor
final class SessionCleanupCenterBackgroundTests: XCTestCase {
    private var streamer: ScriptedCleanupStreamer!
    private var center: SessionCleanupCenter!

    override func setUp() async throws {
        streamer = ScriptedCleanupStreamer()
        center = SessionCleanupCenter(runner: nil, streamer: streamer)
        center.baseEnvironment = { [:] }
    }

    override func tearDown() async throws {
        streamer.finishAll()
        streamer = nil
        center = nil
    }

    private static let cleanDone = CleanupStreamFixture.doneApply(
        #"{"key":"branch:feat/a","kind":"branch","name":"feat/a","action":"remove","done":true}"#
    )

    private func started() async -> ScriptedCleanupStreamer.Run? {
        await waitUntil("the apply started") { !self.streamer.runs.isEmpty }
        return streamer.runs.first
    }

    func testNonzeroExitAfterDoneIsCouldNot() async throws {
        let apply = Task { await center.applyInBackground(sessionID: 9, workbenchID: 2) }
        let run = try await XCTUnwrapAsync(await started())
        run.send(Self.cleanDone)
        run.finish(status: 1, message: "watchtower exited with code 1")

        let result = await apply.value

        XCTAssertNotNil(result.result)
        XCTAssertEqual(result.runError, "watchtower exited with code 1")
        guard case .notFullyCleaned = SessionAutoCleanupOutcome.evaluate(
            result: result.result, title: "T", runError: result.runError
        ) else { return XCTFail("a failed exit after done is never clean") }
    }

    func testChildThatDoesNotExitAfterDoneIsStoppedAndIsCouldNot() async throws {
        // The wait after `done` goes through the `backgroundSleep` seam: no
        // real clock (an hour-long limit would hang a real sleep).
        let clock = DurationGateClock()
        center.backgroundSleep = { await clock.sleep($0) }
        center.exitAfterDoneLimit = .seconds(3600)
        let apply = Task { await center.applyInBackground(sessionID: 9, workbenchID: 2) }
        let run = try await XCTUnwrapAsync(await started())
        run.send(Self.cleanDone)

        await clock.untilWaiting(.seconds(3600))
        XCTAssertTrue(run.groupStopGraces.isEmpty, "not stopped before the limit passed")
        clock.pass(.seconds(3600))
        let result = await apply.value
        await clock.untilWaiting(.seconds(600))
        clock.passAll() // the cancelled watchdog's sleep

        XCTAssertEqual(run.groupStopGraces, [.seconds(5)], "its group is stopped")
        XCTAssertNotNil(result.runError, "a stopped child is never a clean outcome")
    }

    func testCleanExitAfterDoneIsClean() async throws {
        let apply = Task { await center.applyInBackground(sessionID: 9, workbenchID: 2) }
        let run = try await XCTUnwrapAsync(await started())
        run.send(Self.cleanDone)
        run.finish(status: 0)

        let result = await apply.value

        XCTAssertNil(result.runError)
        XCTAssertEqual(result.result?.items.first?.done, true)
    }

    /// The slot stays taken after `done` until the child was reaped.
    func testSlotIsFreedOnlyOnceTheChildWasReaped() async throws {
        let apply = Task { await center.applyInBackground(sessionID: 9, workbenchID: 2) }
        let run = try await XCTUnwrapAsync(await started())
        run.send(Self.cleanDone)
        // The apply has read `done` once it waits for the child's exit.
        await run.untilExitAwaited()
        let (waits, signal) = AsyncStream.makeStream(of: Int64.self)
        center.onSlotWait = { signal.yield($0) }
        var next = false
        let waiter = Task {
            await center.acquireSlot(workbenchID: 2)
            next = true
            center.releaseSlot(workbenchID: 2)
        }
        var events = waits.makeAsyncIterator()
        let waited = await events.next()
        XCTAssertEqual(waited, 2, "the next caller waits for the slot")
        XCTAssertFalse(next, "done alone does not free the slot")

        run.finish(status: 0)
        _ = await apply.value
        await waiter.value
        XCTAssertTrue(next)
    }

    /// The quit runs while the apply waits for its environment: nothing is
    /// spawned after it.
    func testQuitDuringTheEnvironmentWaitSpawnsNothing() async throws {
        let gate = EnvironmentGate()
        center.baseEnvironment = { await gate.wait() }
        let apply = Task { await center.applyInBackground(sessionID: 9, workbenchID: 2) }
        await gate.untilWaiting()

        await center.stopBackgroundApplies()
        gate.open()
        let result = await apply.value

        XCTAssertTrue(streamer.runs.isEmpty, "no child after the quit")
        XCTAssertEqual(result.runError, SessionCleanupCenter.quitRunError)
    }

    func testBackgroundApplyArguments() async throws {
        center.liveSessionIDs = { [4, 9] }
        let apply = Task { await center.applyInBackground(sessionID: 9, workbenchID: 2) }
        let run = try await XCTUnwrapAsync(await started())
        run.send(Self.cleanDone)
        run.finish()
        _ = await apply.value

        XCTAssertEqual(run.args, ["workbench", "cleanup", "--session=9", "--workbench=2", "--live-session=4",
                                  "--apply", "--json", "--stream"])
    }

    // MARK: - Stop and Clean Up (spec 2026-12-22-stop-and-clean-up)

    private static let holdersOutput = ["{", #"  "processes": ["#, #"    {"key": "process:1:a b", "pid": 1,"#,
                                        #"     "name": "zsh", "stoppable": true}"#, "  ]", "}"]

    private func startedListing() async throws -> (Task<SessionHolderList, Error>, ScriptedCleanupStreamer.Run) {
        let center = try XCTUnwrap(center)
        let listing = Task { try await center.sessionHolders(sessionID: 1, workbenchID: 2) }
        return (listing, try await XCTUnwrapAsync(await started()))
    }

    func testStopKeysAreFlagsOfTheApply() async throws {
        let apply = Task { await center.applyInBackground(sessionID: 9, workbenchID: 2, stopping: ["process:1:a b"]) }
        let run = try await XCTUnwrapAsync(await started())
        run.send(Self.cleanDone)
        run.finish()
        _ = await apply.value

        XCTAssertEqual(run.args, ["workbench", "cleanup", "--session=9", "--workbench=2", "--apply",
                                  "--stop-process=process:1:a b", "--json", "--stream"])
    }

    func testListingArgumentsAndResult() async throws {
        center.liveSessionIDs = { [1, 4] }
        center.baseEnvironment = { ["HOME": "/tmp/acme", SessionCleanupCenter.terminalSessionVariable: "7"] }
        let (listing, run) = try await startedListing()
        XCTAssertFalse(center.isApplyingInBackground(sessionID: 1), "a listing is no apply")
        Self.holdersOutput.forEach { run.send($0) }
        run.finish()

        let list = try await listing.value

        XCTAssertEqual(list.processes, [SessionHolder(key: "process:1:a b", pid: 1, name: "zsh", stoppable: true)])
        XCTAssertEqual(run.args, ["workbench", "cleanup", "--session=1", "--workbench=2", "--live-session=4",
                                  "--processes", "--json"])
        XCTAssertEqual(run.environment, ["HOME": "/tmp/acme"])
    }

    func testListingNonzeroExitThrowsItsMessage() async throws {
        let (listing, run) = try await startedListing()
        Self.holdersOutput.forEach { run.send($0) }
        run.finish(status: 1, message: "the session host did not answer")

        do {
            _ = try await listing.value
            XCTFail("a failed listing is no list")
        } catch {
            XCTAssertEqual(error.localizedDescription, "the session host did not answer")
        }
    }

    func testListingThatDoesNotDecodeThrows() async throws {
        let (listing, run) = try await startedListing()
        run.send("{}")
        run.finish()

        do {
            _ = try await listing.value
            XCTFail("output without processes is not an empty list")
        } catch {
            XCTAssertTrue(error is DecodingError, "\(error)")
        }
    }

    func testListingTimeoutIsBounded() async throws {
        let clock = DurationGateClock()
        center.backgroundSleep = { await clock.sleep($0) }
        streamer.ignoresStop = true
        let (listing, run) = try await startedListing()

        await clock.untilWaiting(.seconds(60))
        XCTAssertTrue(run.groupStopGraces.isEmpty, "not stopped before the limit passed")
        clock.pass(.seconds(60))
        await clock.untilWaiting(.seconds(6))
        XCTAssertEqual(run.groupStopGraces, [.seconds(5)])
        clock.pass(.seconds(6))

        do {
            _ = try await listing.value
            XCTFail("a stopped listing is no list")
        } catch {
            XCTAssertEqual(error as? SessionCleanupCenter.HoldersError, .timedOut)
        }
        XCTAssertEqual(run.groupStopGraces, [.seconds(5)], "stopped once")
    }

    func testQuitStopsTheListingWithinTheGrace() async throws {
        let clock = DurationGateClock()
        center.backgroundSleep = { await clock.sleep($0) }
        streamer.ignoresStop = true
        let (listing, run) = try await startedListing()
        await clock.untilWaiting(.seconds(60))

        let center = try XCTUnwrap(center)
        let quit = Task { await center.stopBackgroundApplies() }
        await clock.untilWaiting(.seconds(6))
        XCTAssertEqual(run.groupStopGraces, [.seconds(5)])
        clock.pass(.seconds(6))
        await quit.value // the child never exited

        await assertQuits { try await center.sessionHolders(sessionID: 1, workbenchID: 2) }
        XCTAssertEqual(streamer.runs.count, 1, "no listing starts after the quit")
        run.finish(status: 143)
        await assertQuits { try await listing.value }
        clock.passAll() // the cancelled watchdog's sleep
    }

    func testQuitDuringTheListingsEnvironmentWaitSpawnsNothing() async throws {
        let gate = EnvironmentGate()
        center.baseEnvironment = { await gate.wait() }
        let center = try XCTUnwrap(center)
        let listing = Task { try await center.sessionHolders(sessionID: 1, workbenchID: 2) }
        await gate.untilWaiting()

        await center.stopBackgroundApplies()
        gate.open()

        await assertQuits { try await listing.value }
        XCTAssertTrue(streamer.runs.isEmpty, "no child after the quit")
    }

    private func assertQuits(
        file: StaticString = #filePath, line: UInt = #line, _ listing: () async throws -> SessionHolderList
    ) async {
        do {
            _ = try await listing()
            XCTFail("no list after the quit", file: file, line: line)
        } catch {
            XCTAssertEqual(error as? SessionCleanupCenter.HoldersError, .quit, file: file, line: line)
        }
    }
}

/// `XCTUnwrap` over a value read with `await`.
func XCTUnwrapAsync<T>(_ value: T?, file: StaticString = #filePath, line: UInt = #line) async throws -> T {
    try XCTUnwrap(value, file: file, line: line)
}

/// An environment read held until `open()`.
@MainActor
private final class EnvironmentGate {
    private var waiting: [CheckedContinuation<Void, Never>] = []
    private var watchers: [CheckedContinuation<Void, Never>] = []
    private var isOpen = false

    func wait() async -> [String: String] {
        if !isOpen {
            await withCheckedContinuation { continuation in
                waiting.append(continuation)
                let watching = watchers
                watchers = []
                watching.forEach { $0.resume() }
            }
        }
        return [:]
    }

    func untilWaiting() async {
        guard waiting.isEmpty else { return }
        await withCheckedContinuation { watchers.append($0) }
    }

    func open() {
        isOpen = true
        let resumed = waiting
        waiting = []
        resumed.forEach { $0.resume() }
    }
}

/// A fake clock for `backgroundSleep`: each sleep waits until the test
/// passes its duration — the watchdog's and the wait after `done` apart.
@MainActor
private final class DurationGateClock {
    private var sleepers: [(Duration, CheckedContinuation<Void, Never>)] = []
    private var watchers: [(Duration, CheckedContinuation<Void, Never>)] = []

    nonisolated func sleep(_ duration: Duration) async {
        await enqueue(duration)
    }

    private func enqueue(_ duration: Duration) async {
        await withCheckedContinuation { continuation in
            sleepers.append((duration, continuation))
            let ready = watchers.filter { $0.0 == duration }
            watchers.removeAll { $0.0 == duration }
            ready.forEach { $0.1.resume() }
        }
    }

    func untilWaiting(_ duration: Duration) async {
        guard !sleepers.contains(where: { $0.0 == duration }) else { return }
        await withCheckedContinuation { watchers.append((duration, $0)) }
    }

    func pass(_ duration: Duration) {
        let resumed = sleepers.filter { $0.0 == duration }
        sleepers.removeAll { $0.0 == duration }
        resumed.forEach { $0.1.resume() }
    }

    func passAll() {
        let resumed = sleepers
        sleepers = []
        resumed.forEach { $0.1.resume() }
    }
}
