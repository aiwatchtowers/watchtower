import XCTest
import GRDB
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

/// Stop and Clean Up… on a Not fully cleaned row (spec
/// 2026-12-22-stop-and-clean-up-design, "The app"): the press lists the
/// processes, the sheet confirms, the queued cleanup gets the confirmed keys
/// once. No subprocess is spawned: the listings are fed by hand, the applies
/// answer from a list.
@MainActor
final class WorkbenchesViewModelStopAndCleanUpTests: XCTestCase {
    private var pool: DatabasePool!
    private var path: String!
    private var defaults: UserDefaults!
    private var folder: URL!
    private var terminals: TerminalCenter!
    private var streamers: [StopAndCleanUpStreamer] = []
    /// Opened at teardown at the latest: a write waiting on it ends.
    private var gates: [CallSignal] = []

    override func setUpWithError() throws {
        (pool, path) = try TestDatabase.createPool()
        defaults = try XCTUnwrap(UserDefaults(suiteName: "WorkbenchesViewModelStopAndCleanUpTests-\(UUID().uuidString)"))
        folder = FileManager.default.temporaryDirectory.appendingPathComponent("wt stop \(UUID().uuidString)", isDirectory: true)
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        terminals = TerminalCenter { FakeTerminalSession(pid: 0) }
        terminals.shell = { "/bin/zsh" }
        terminals.transcriptExists = { _ in true }
    }

    override func tearDown() {
        gates.forEach { $0.hit() }
        gates = []
        streamers.forEach { $0.finishAll() }
        streamers = []
        // Either may be nil when setUpWithError threw.
        if let folder { try? FileManager.default.removeItem(at: folder) }
        if let path { TestDatabase.cleanup(path: path) }
        super.tearDown()
    }

    // MARK: - Harness

    private static let claudeKey = "process:5321:Tue Dec 22 10:00:00 2026"
    private static let nodeKey = "process:5322:Tue Dec 22 10:00:05 2026"
    private static let zshKey = "process:5324:Tue Dec 22 10:00:06 2026"
    private static let allKeys = [claudeKey, nodeKey, zshKey]

    private static let refusedRow = """
    {"key": "process:5377:Tue Dec 22 10:02:00 2026", "pid": 5377, "name": "claude", "stoppable": false,
     "refusal": "session_unfinished", "programs": []}
    """

    /// Over several lines, as the command prints it: a row with two keyed
    /// programs and one outside the worktree, then a refused row.
    private static let holders = """
    {
      "processes": [
        {
          "key": "\(claudeKey)", "pid": 5321, "name": "claude", "stoppable": true,
          "programs": [
            {"key": "\(nodeKey)", "pid": 5322, "name": "node"},
            {"key": "\(zshKey)", "pid": 5324, "name": "zsh"},
            {"key": "", "pid": 5323, "name": "make"}
          ]
        },
        \(refusedRow)
      ]
    }
    """
    private static let refusedOnly = "{\"processes\": [\n\(refusedRow)\n]}"
    private static let nothingRuns = "{\n  \"processes\": []\n}"

    /// The first apply marks the row; `then` answers the next ones.
    private func makeVM(
        then replies: [Result<Data, Error>] = []
    ) -> (vm: WorkbenchesViewModel, streamer: StopAndCleanUpStreamer) {
        let vm = WorkbenchesViewModel(dbPool: pool, cli: WorkbenchCLI(runner: FakeCLIRunner()), defaults: defaults,
                                      terminalCenter: terminals)
        vm.titleService = { _ in .init(title: "", written: false) }
        vm.deleteSleep = { _ in }
        vm.cleanupNoticeSleep = { _ in }
        let streamer = StopAndCleanUpStreamer(applies: [.success(AutoCleanupFixture.processRunning)] + replies)
        streamers.append(streamer)
        let cleanup = SessionCleanupCenter(runner: nil, streamer: streamer)
        cleanup.baseEnvironment = { [:] }
        cleanup.liveSessionIDs = { [terminals] in terminals?.liveIDs ?? [] }
        vm.sessionCleanup = cleanup
        return (vm, streamer)
    }

    /// A session “T” whose first cleanup a process held.
    private func markedRow(_ vm: WorkbenchesViewModel) async throws -> TerminalSession {
        // A folder of its own: one folder is one workbench.
        let url = folder.appendingPathComponent("acme-\(UUID().uuidString)", isDirectory: true)
        try FileManager.default.createDirectory(at: url, withIntermediateDirectories: true)
        let acme = url.path
        let row = try await pool.write { db in
            let workbenchID = try TestDatabase.insertWorkbench(db, name: "acme", folder: acme)
            return try TerminalSessionQueries.create(db, .init(
                projectID: workbenchID, kind: .claude, title: "T", targetID: nil, folderPath: acme,
                claudeSessionID: UUID().uuidString.lowercased()
            ))
        }
        let workbenchID = try XCTUnwrap(row.projectID)
        await vm.reload()
        vm.selectedWorkbenchID = workbenchID
        await vm.loadSessions(projectID: workbenchID)
        await vm.delete(row)
        await vm.deleteCommitTask?.value
        await vm.autoCleanupIdle()
        XCTAssertEqual(vm.notFullyCleaned[row.id]?.heldByProcess, true)
        return row
    }

    /// Presses Stop and Clean Up… and waits until the `nth` listing runs.
    private func press(
        _ vm: WorkbenchesViewModel, _ id: Int64, _ streamer: StopAndCleanUpStreamer, nth: Int = 1
    ) async -> (task: Task<Void, Never>, listing: ScriptedCleanupStreamer.Run) {
        let task = Task { await vm.stopAndCleanUp(id) }
        await waitUntil("the listing started") { streamer.listings.runs.count >= nth }
        return (task, streamer.listings.runs[nth - 1])
    }

    private func answer(_ listing: ScriptedCleanupStreamer.Run, _ json: String) {
        json.split(separator: "\n").forEach { listing.send(String($0)) }
        listing.finish()
    }

    /// A press whose listing answers `json`, to its end; the sheet it opened.
    @discardableResult
    private func pressed(
        _ vm: WorkbenchesViewModel, _ id: Int64, _ streamer: StopAndCleanUpStreamer, _ json: String, nth: Int = 1
    ) async -> StopConfirmation? {
        let (task, listing) = await press(vm, id, streamer, nth: nth)
        answer(listing, json)
        await task.value
        return vm.stopConfirmation
    }

    private func stopFlags(_ run: ScriptedCleanupStreamer.Run?) -> [String]? {
        run?.args.filter { $0.hasPrefix("--stop-process") }
    }

    private func gate() -> CallSignal {
        let gate = CallSignal()
        gates.append(gate)
        return gate
    }

    private func exists(_ id: Int64) async throws -> Bool {
        try await pool.read { try TerminalSessionQueries.fetch($0, id: id) } != nil
    }

    private func isMarked(_ id: Int64) async throws -> Bool {
        try await pool.read { try TerminalSessionQueries.deleteRequestMark($0, id: id).mark } != nil
    }

    private func assertNothingQueued(
        _ vm: WorkbenchesViewModel, _ streamer: StopAndCleanUpStreamer, file: StaticString = #filePath, line: UInt = #line
    ) {
        XCTAssertTrue(vm.autoCleanupQueue.isEmpty, "nothing queued", file: file, line: line)
        XCTAssertEqual(streamer.applies.runs.count, 1, "only the delete's own cleanup ran", file: file, line: line)
        XCTAssertTrue(vm.autoCleanupStopKeys.isEmpty, "no key kept", file: file, line: line)
        XCTAssertTrue(vm.cleaningAfterStop.isEmpty, file: file, line: line)
    }

    // MARK: - The press

    func testPressListsAndOpensTheSheet() async throws {
        let (vm, streamer) = makeVM()
        let row = try await markedRow(vm)

        let (task, listing) = await press(vm, row.id, streamer)
        XCTAssertTrue(vm.autoCleanupBusy.contains(row.id), "its actions are off during the listing")
        XCTAssertNil(vm.stopConfirmation)
        answer(listing, Self.holders)
        await task.value

        let sheet = try XCTUnwrap(vm.stopConfirmation)
        XCTAssertEqual(sheet.sessionID, row.id)
        XCTAssertEqual(sheet.workbenchID, row.projectID)
        XCTAssertEqual(sheet.title, "T")
        XCTAssertEqual(sheet.processes.map(\.pid), [5321, 5377])
        XCTAssertFalse(vm.autoCleanupBusy.contains(row.id), "free with the sheet open")
        assertNothingQueued(vm, streamer)
    }

    func testEmptyListCleansUpAtOnce() async throws {
        let (vm, streamer) = makeVM(then: [.success(CleanupFixture.applied)])
        let row = try await markedRow(vm)

        let sheet = await pressed(vm, row.id, streamer, Self.nothingRuns)
        XCTAssertNil(sheet)
        await vm.autoCleanupIdle()

        XCTAssertEqual(streamer.applies.runs.count, 2)
        XCTAssertEqual(stopFlags(streamer.applies.runs.last), [])
        let kept = try await exists(row.id)
        XCTAssertFalse(kept, "cleaned up and gone")
    }

    /// The worktree is kept for its changes, but the program did not stop:
    /// the row stays, and the owner can stop it again.
    func testSurvivorInAWorktreeKeptOnPurposeCanBeStoppedAgain() async throws {
        let survived = Data("""
        {"session_id":9,"workbench_id":2,"mode":"apply","items":[
          {"key":"worktree:/tmp/example/.claude/worktrees/x","kind":"worktree","name":"x","branch":"feat/x",
           "action":"keep","reason":"uncommitted_changes"}
        ],"stopped":[{"key":"\(Self.claudeKey)","pid":5321,"name":"claude","outcome":"survived"}]}
        """.utf8)
        let (vm, streamer) = makeVM(then: [.success(survived), .success(CleanupFixture.applied)])
        let row = try await markedRow(vm)

        let opened = await pressed(vm, row.id, streamer, Self.holders)
        vm.confirmStop(try XCTUnwrap(opened))
        await vm.autoCleanupIdle()
        XCTAssertEqual(vm.notFullyCleaned[row.id], NotFullyCleanedMark(
            text: "Not fully cleaned: claude (pid 5321) did not stop.", heldByProcess: true
        ))
        // No row, no second listing: the press below would wait for it.
        guard try await exists(row.id) else { return XCTFail("the row is gone") }

        let again = await pressed(vm, row.id, streamer, Self.holders, nth: 2)
        vm.confirmStop(try XCTUnwrap(again))
        await vm.autoCleanupIdle()
        XCTAssertEqual(stopFlags(streamer.applies.runs.last), Self.allKeys.map { "--stop-process=\($0)" })
        let left = try await exists(row.id)
        XCTAssertFalse(left, "cleaned up and gone")
    }

    func testListingFailureMarksTheRow() async throws {
        let (vm, streamer) = makeVM()
        let row = try await markedRow(vm)

        let (task, listing) = await press(vm, row.id, streamer)
        listing.finish(status: 1, message: "the session host did not answer")
        await task.value
        XCTAssertEqual(vm.notFullyCleaned[row.id], SessionAutoCleanupOutcome.listingFailedMark)
        XCTAssertNil(vm.stopConfirmation)
        XCTAssertFalse(vm.autoCleanupBusy.contains(row.id))

        // The same for a listing that takes too long.
        vm.notFullyCleaned[row.id] = NotFullyCleanedMark(text: "held", heldByProcess: true)
        let limit = gate()
        vm.sessionCleanup?.backgroundSleep = { duration in
            // Only the 60 s limit is held; the stop's own bound passes at once.
            if duration == .seconds(60) { await limit.until(1) }
        }
        let (slow, second) = await press(vm, row.id, streamer, nth: 2)
        limit.hit()
        await slow.value

        XCTAssertEqual(second.groupStopGraces, [.seconds(5)])
        XCTAssertEqual(vm.notFullyCleaned[row.id], SessionAutoCleanupOutcome.listingFailedMark)
        XCTAssertNil(vm.stopConfirmation)
        assertNothingQueued(vm, streamer)
    }

    /// A failed read of the row's own mark is a listing that failed: nothing
    /// is decided on a guess.
    func testUnreadableMarkMarksTheRow() async throws {
        let (vm, streamer) = makeVM()
        let row = try await markedRow(vm)
        vm.deleteMarkRead = { _ in throw DatabaseError(resultCode: .SQLITE_BUSY) }

        await vm.stopAndCleanUp(row.id)

        XCTAssertEqual(vm.notFullyCleaned[row.id], SessionAutoCleanupOutcome.listingFailedMark)
        XCTAssertNil(vm.stopConfirmation)
        XCTAssertFalse(vm.autoCleanupBusy.contains(row.id))
        assertNothingQueued(vm, streamer)
    }

    func testSecondPressWhileListingDoesNothing() async throws {
        let (vm, streamer) = makeVM()
        let row = try await markedRow(vm)

        let (task, listing) = await press(vm, row.id, streamer)
        await vm.stopAndCleanUp(row.id)
        XCTAssertTrue(vm.autoCleanupBusy.contains(row.id), "still the first press's")
        answer(listing, Self.holders)
        await task.value

        XCTAssertEqual(streamer.listings.runs.count, 1)
        XCTAssertNotNil(vm.stopConfirmation)
    }

    /// Two rows listed at once: the sheet already open is not swapped under
    /// the owner's pointer.
    func testASecondRowsListingDoesNotReplaceTheOpenSheet() async throws {
        let (vm, streamer) = makeVM()
        let first = try await markedRow(vm)
        let second = try await markedRow(vm)
        let (firstPress, firstListing) = await press(vm, first.id, streamer)
        let (secondPress, secondListing) = await press(vm, second.id, streamer, nth: 2)
        answer(firstListing, Self.holders)
        await firstPress.value
        answer(secondListing, Self.holders)
        await secondPress.value

        XCTAssertEqual(vm.stopConfirmation?.sessionID, first.id)
        XCTAssertFalse(vm.autoCleanupBusy.contains(second.id), "free for a new press")
        XCTAssertNotNil(vm.notFullyCleaned[second.id])
    }

    func testCancelFreesTheRow() async throws {
        let (vm, streamer) = makeVM()
        let row = try await markedRow(vm)
        await pressed(vm, row.id, streamer, Self.holders)

        vm.cancelStop()
        XCTAssertNil(vm.stopConfirmation)
        XCTAssertNotNil(vm.notFullyCleaned[row.id])
        assertNothingQueued(vm, streamer)

        let again = await pressed(vm, row.id, streamer, Self.holders, nth: 2)
        XCTAssertNotNil(again)
    }

    // MARK: - Confirm

    func testConfirmQueuesWithKeysOnce() async throws {
        let (vm, streamer) = makeVM(then: [.success(AutoCleanupFixture.processRunning)])
        let row = try await markedRow(vm)
        let opened = await pressed(vm, row.id, streamer, Self.holders)
        let sheet = try XCTUnwrap(opened)

        vm.confirmStop(sheet)
        vm.confirmStop(sheet)

        XCTAssertNil(vm.stopConfirmation)
        XCTAssertTrue(vm.cleaningAgain.contains(row.id))
        XCTAssertNil(vm.notFullyCleaned[row.id])
        await vm.autoCleanupIdle()
        XCTAssertEqual(streamer.applies.runs.count, 2)
        XCTAssertEqual(stopFlags(streamer.applies.runs.last), Self.allKeys.map { "--stop-process=\($0)" })
        XCTAssertTrue(vm.autoCleanupStopKeys.isEmpty)
        XCTAssertNotNil(vm.notFullyCleaned[row.id])

        vm.confirmStop(sheet)
        XCTAssertTrue(vm.autoCleanupQueue.isEmpty, "a confirmation is used once")
        vm.cleanUpAgain(row.id)
        await vm.autoCleanupIdle()
        XCTAssertEqual(streamer.applies.runs.count, 3)
        XCTAssertEqual(stopFlags(streamer.applies.runs.last), [], "Clean Up Again stops nothing")
    }

    func testConfirmWithNothingToStopDoesNothing() async throws {
        let (vm, streamer) = makeVM()
        let row = try await markedRow(vm)
        let opened = await pressed(vm, row.id, streamer, Self.refusedOnly)
        let sheet = try XCTUnwrap(opened)
        XCTAssertEqual(sheet.stopKeys, [])

        vm.confirmStop(sheet)

        XCTAssertNotNil(vm.notFullyCleaned[row.id])
        assertNothingQueued(vm, streamer)
    }

    func testTitleCountsSignalledProcesses() async throws {
        let (vm, streamer) = makeVM()
        let row = try await markedRow(vm)
        let sheet = await pressed(vm, row.id, streamer, Self.holders)
        XCTAssertEqual(sheet?.stopKeys.count, 3, "not the program outside the worktree, not the refused row")
        XCTAssertEqual(sheet?.stopKeys, Self.allKeys)
    }

    func testRunningCleanupKeepsTheStopButton() async throws {
        let (vm, streamer) = makeVM(then: [.success(AutoCleanupFixture.processRunning)])
        let row = try await markedRow(vm)
        streamer.applies.holdsCalls = true

        // After Confirm.
        let opened = await pressed(vm, row.id, streamer, Self.holders)
        vm.confirmStop(try XCTUnwrap(opened))
        await streamer.applies.untilHeld(1)
        XCTAssertTrue(vm.cleaningAfterStop.contains(row.id))
        streamer.applies.release()
        await vm.autoCleanupIdle()
        XCTAssertFalse(vm.cleaningAfterStop.contains(row.id))

        // After an empty list.
        await pressed(vm, row.id, streamer, Self.nothingRuns, nth: 2)
        await streamer.applies.untilHeld(1)
        XCTAssertTrue(vm.cleaningAfterStop.contains(row.id))
        streamer.applies.release()
        await vm.autoCleanupIdle()
        XCTAssertFalse(vm.cleaningAfterStop.contains(row.id))

        // Clean Up Again never.
        vm.cleanUpAgain(row.id)
        await streamer.applies.untilHeld(1)
        XCTAssertTrue(vm.cleaningAgain.contains(row.id))
        XCTAssertFalse(vm.cleaningAfterStop.contains(row.id))
        streamer.applies.release()
        await vm.autoCleanupIdle()

        // Out of the queue: the hub closed the row.
        await pressed(vm, row.id, streamer, Self.nothingRuns, nth: 3)
        await streamer.applies.untilHeld(1)
        vm.dropClosedElsewhere(row.id)
        XCTAssertFalse(vm.cleaningAfterStop.contains(row.id))
        streamer.applies.release()
        await vm.autoCleanupIdle()
    }

    // MARK: - Decided while the cleanup waits for the workbench's slot

    private struct ReadFailure: LocalizedError {
        var errorDescription: String? { "the database is busy" }
    }

    /// Confirms `row`'s sheet while another apply holds the workbench's
    /// slot; returns once the row's cleanup waits for it.
    private func confirmedBehindTheSlot(
        _ vm: WorkbenchesViewModel, _ row: TerminalSession, _ streamer: StopAndCleanUpStreamer
    ) async throws -> (center: SessionCleanupCenter, workbenchID: Int64) {
        let center = try XCTUnwrap(vm.sessionCleanup)
        let workbenchID = try XCTUnwrap(row.projectID)
        let opened = await pressed(vm, row.id, streamer, Self.holders)
        await center.acquireSlot(workbenchID: workbenchID)
        let waiting = gate()
        center.onSlotWait = { _ in waiting.hit() }
        vm.confirmStop(try XCTUnwrap(opened))
        await waiting.until(1)
        return (center, workbenchID)
    }

    func testClosedElsewhereDuringTheSlotWaitStopsNothing() async throws {
        let (vm, streamer) = makeVM(then: [.success(CleanupFixture.applied)])
        let row = try await markedRow(vm)
        let (center, workbenchID) = try await confirmedBehindTheSlot(vm, row, streamer)

        vm.dropClosedElsewhere(row.id)
        center.releaseSlot(workbenchID: workbenchID)
        await vm.autoCleanupIdle()

        assertNothingQueued(vm, streamer)
        XCTAssertNil(vm.notFullyCleaned[row.id])
        XCTAssertFalse(center.isApplying(workbenchID: workbenchID))
    }

    func testResumedElsewhereDuringTheSlotWaitStopsNothing() async throws {
        let (vm, streamer) = makeVM(then: [.success(CleanupFixture.applied)])
        let row = try await markedRow(vm)
        let (center, workbenchID) = try await confirmedBehindTheSlot(vm, row, streamer)

        try await pool.write { try TerminalSessionQueries.clearDeleteRequested($0, id: row.id) }
        center.releaseSlot(workbenchID: workbenchID)
        await vm.autoCleanupIdle()

        assertNothingQueued(vm, streamer)
        XCTAssertNil(vm.notFullyCleaned[row.id])
        XCTAssertFalse(vm.cleaningAgain.contains(row.id))
        let kept = try await exists(row.id)
        XCTAssertTrue(kept)
    }

    /// The hub's event comes while the last check reads the mark.
    func testClosedElsewhereDuringTheLastCheckStopsNothing() async throws {
        let (vm, streamer) = makeVM(then: [.success(CleanupFixture.applied)])
        let row = try await markedRow(vm)
        let (center, workbenchID) = try await confirmedBehindTheSlot(vm, row, streamer)
        let (reading, answer) = holdMarkRead(vm)

        center.releaseSlot(workbenchID: workbenchID)
        await reading.until(1)
        vm.dropClosedElsewhere(row.id)
        answer.hit()
        await vm.autoCleanupIdle()

        assertNothingQueued(vm, streamer)
    }

    func testQuitDuringTheLastCheckStartsNothing() async throws {
        let (vm, streamer) = makeVM(then: [.success(CleanupFixture.applied)])
        let row = try await markedRow(vm)
        let (center, workbenchID) = try await confirmedBehindTheSlot(vm, row, streamer)
        let (reading, answer) = holdMarkRead(vm)

        center.releaseSlot(workbenchID: workbenchID)
        await reading.until(1)
        await vm.stopAutoCleanupForQuit()
        answer.hit()
        await vm.autoCleanupIdle()

        XCTAssertEqual(streamer.applies.runs.count, 1, "nothing is spawned after the quit")
        XCTAssertTrue(vm.autoCleanupStopKeys.isEmpty)
        let marked = try await isMarked(row.id)
        XCTAssertTrue(marked, "the next launch cleans it up")
    }

    /// The quit's first step (`commitPendingDeletesForQuit`) stops the queue
    /// before the applies are stopped: a cleanup still waiting for its slot
    /// must not start in between, only to be ended part-way.
    func testQuitsFirstStepStartsNoWaitingStop() async throws {
        let (vm, streamer) = makeVM(then: [.success(CleanupFixture.applied)])
        let row = try await markedRow(vm)
        let (center, workbenchID) = try await confirmedBehindTheSlot(vm, row, streamer)
        vm.quitDeleteTimeout = { _, _ in }

        await vm.commitPendingDeletesForQuit()
        center.releaseSlot(workbenchID: workbenchID)
        await vm.autoCleanupIdle()

        XCTAssertEqual(streamer.applies.runs.count, 1, "nothing is spawned once the queue stopped")
        let marked = try await isMarked(row.id)
        XCTAssertTrue(marked, "the next launch cleans it up")
    }

    /// The same when the quit's first step comes during the last check.
    func testQuitsFirstStepDuringTheLastCheckStartsNothing() async throws {
        let (vm, streamer) = makeVM(then: [.success(CleanupFixture.applied)])
        let row = try await markedRow(vm)
        let (center, workbenchID) = try await confirmedBehindTheSlot(vm, row, streamer)
        let (reading, answer) = holdMarkRead(vm)
        vm.quitDeleteTimeout = { _, _ in }

        center.releaseSlot(workbenchID: workbenchID)
        await reading.until(1)
        await vm.commitPendingDeletesForQuit()
        answer.hit()
        await vm.autoCleanupIdle()

        XCTAssertEqual(streamer.applies.runs.count, 1, "nothing is spawned once the queue stopped")
        let marked = try await isMarked(row.id)
        XCTAssertTrue(marked, "the next launch cleans it up")
    }

    /// The mark reads from now on: `reading` counts them, each waits for `answer`.
    private func holdMarkRead(_ vm: WorkbenchesViewModel) -> (reading: CallSignal, answer: CallSignal) {
        let (reading, answer) = (gate(), gate())
        let read = vm.deleteMarkRead
        vm.deleteMarkRead = { id in
            reading.hit()
            await answer.until(1)
            return try await read(id)
        }
        return (reading, answer)
    }

    // MARK: - A mark that cannot be read

    private func assertMarkedAndRetryable(
        _ vm: WorkbenchesViewModel, _ row: TerminalSession, file: StaticString = #filePath, line: UInt = #line
    ) async throws {
        XCTAssertNotNil(vm.notFullyCleaned[row.id], "it says why", file: file, line: line)
        XCTAssertNotNil(vm.notFullyCleanedRow(row.id), "still listed", file: file, line: line)
        XCTAssertTrue(vm.markedRowIsFree(row.id), "a new press works", file: file, line: line)
        XCTAssertFalse(vm.cleaningAgain.contains(row.id), file: file, line: line)
        XCTAssertTrue(vm.cleaningAfterStop.isEmpty, file: file, line: line)
        XCTAssertTrue(vm.autoCleanupStopKeys.isEmpty, file: file, line: line)
        let marked = try await isMarked(row.id)
        XCTAssertTrue(marked, "never deleted on a guess", file: file, line: line)
    }

    func testUnreadableMarkBeforeTheRunStartsNothingAndMarksTheRow() async throws {
        // Before the slot is asked for.
        let (vm, streamer) = makeVM(then: [.success(CleanupFixture.applied)])
        let first = try await markedRow(vm)
        let opened = await pressed(vm, first.id, streamer, Self.holders)
        vm.deleteMarkRead = { _ in throw ReadFailure() }
        vm.confirmStop(try XCTUnwrap(opened))
        await vm.autoCleanupIdle()
        XCTAssertEqual(streamer.applies.runs.count, 1)
        try await assertMarkedAndRetryable(vm, first)
        XCTAssertEqual(vm.notFullyCleaned[first.id]?.text.contains("the database is busy"), true)

        // Once the slot is held.
        let (other, otherStreamer) = makeVM(then: [.success(CleanupFixture.applied)])
        let second = try await markedRow(other)
        let (center, workbenchID) = try await confirmedBehindTheSlot(other, second, otherStreamer)
        other.deleteMarkRead = { _ in throw ReadFailure() }
        center.releaseSlot(workbenchID: workbenchID)
        await other.autoCleanupIdle()
        XCTAssertEqual(otherStreamer.applies.runs.count, 1)
        try await assertMarkedAndRetryable(other, second)
    }

    func testUnreadableMarkAfterTheRunKeepsItsOutcome() async throws {
        for (reply, held) in [(AutoCleanupFixture.processRunning, true), (CleanupFixture.applied, false)] {
            let (vm, streamer) = makeVM(then: [.success(reply)])
            let row = try await markedRow(vm)
            streamer.applies.holdsCalls = true
            let opened = await pressed(vm, row.id, streamer, Self.holders)
            vm.confirmStop(try XCTUnwrap(opened))
            await streamer.applies.untilHeld(1)
            vm.deleteMarkRead = { _ in throw ReadFailure() }
            streamer.applies.release()
            await vm.autoCleanupIdle()

            XCTAssertEqual(streamer.applies.runs.count, 2)
            try await assertMarkedAndRetryable(vm, row)
            XCTAssertEqual(vm.notFullyCleaned[row.id]?.heldByProcess, held)
            XCTAssertEqual(vm.notFullyCleaned[row.id]?.text.contains("the database is busy"), !held)
        }
    }

    // MARK: - A queued row that has not started

    func testClosedElsewhereBeforeTheFirstTurnDropsTheKeys() async throws {
        let (vm, streamer) = makeVM(then: [.success(CleanupFixture.applied)])
        let row = try await markedRow(vm)
        let opened = await pressed(vm, row.id, streamer, Self.holders)
        // The worker's first turn comes after this synchronous stretch.
        vm.confirmStop(try XCTUnwrap(opened))
        XCTAssertEqual(vm.autoCleanupStopKeys[row.id], Self.allKeys)
        vm.dropClosedElsewhere(row.id)
        XCTAssertTrue(vm.autoCleanupStopKeys.isEmpty)

        await vm.autoCleanupIdle()
        assertNothingQueued(vm, streamer)
    }

    func testDiscardedWorkbenchBeforeTheFirstTurnDropsTheKeys() async throws {
        let (vm, streamer) = makeVM(then: [.success(CleanupFixture.applied)])
        let row = try await markedRow(vm)
        let opened = await pressed(vm, row.id, streamer, Self.holders)
        // The worker's first turn comes after this synchronous stretch.
        vm.confirmStop(try XCTUnwrap(opened))
        XCTAssertEqual(vm.autoCleanupStopKeys[row.id], Self.allKeys)
        vm.discardAutoCleanup(workbenchID: try XCTUnwrap(row.projectID))
        XCTAssertTrue(vm.autoCleanupStopKeys.isEmpty)

        await vm.autoCleanupIdle()
        assertNothingQueued(vm, streamer)
    }

    // MARK: - Someone else decides first

    func testResumeWinsOverAnOpenSheet() async throws {
        let (vm, streamer) = makeVM()
        let row = try await markedRow(vm)
        let opened = await pressed(vm, row.id, streamer, Self.holders)
        let sheet = try XCTUnwrap(opened)
        let gate = gate()
        let store = try XCTUnwrap(pool)
        vm.clearDeleteRequestWrite = { id, mark in
            await gate.until(1)
            return try await store.write { try TerminalSessionQueries.clearDeleteRequested($0, id: id, ifMark: mark) }
        }

        let resume = Task { try await vm.resume(row) }
        await waitUntil("the resume holds the row") { vm.autoCleanupBusy.contains(row.id) }
        vm.confirmStop(sheet)
        assertNothingQueued(vm, streamer)
        gate.hit()
        _ = try await resume.value

        XCTAssertNil(vm.stopConfirmation)
        vm.confirmStop(sheet)
        assertNothingQueued(vm, streamer)
        let marked = try await isMarked(row.id)
        XCTAssertFalse(marked, "an ordinary session again")
    }

    func testDeleteAnywayWinsOverAnOpenSheet() async throws {
        let (vm, streamer) = makeVM()
        let row = try await markedRow(vm)
        let opened = await pressed(vm, row.id, streamer, Self.holders)
        let sheet = try XCTUnwrap(opened)

        await vm.deleteAnyway(row.id)
        XCTAssertNil(vm.stopConfirmation, "the sheet closes with its row")
        vm.confirmStop(sheet)

        assertNothingQueued(vm, streamer)
        let kept = try await exists(row.id)
        XCTAssertFalse(kept)
    }

    func testHubDecisionWinsOverAnOpenSheet() async throws {
        let (vm, streamer) = makeVM()
        let row = try await markedRow(vm)
        let opened = await pressed(vm, row.id, streamer, Self.holders)
        let sheet = try XCTUnwrap(opened)

        vm.dropClosedElsewhere(row.id)
        XCTAssertNil(vm.stopConfirmation, "the sheet closes with its row")
        vm.confirmStop(sheet)

        assertNothingQueued(vm, streamer)
    }

    /// The row was resumed elsewhere and no event said so: a reload of the
    /// lists closes the sheet, and a Confirm before it stops nothing.
    func testRowResumedElsewhereWinsOverAnOpenSheet() async throws {
        let (vm, streamer) = makeVM()
        let row = try await markedRow(vm)
        let opened = await pressed(vm, row.id, streamer, Self.holders)
        let sheet = try XCTUnwrap(opened)
        try await pool.write { try TerminalSessionQueries.clearDeleteRequested($0, id: row.id) }

        vm.confirmStop(sheet)
        await vm.autoCleanupIdle()

        assertNothingQueued(vm, streamer)
        XCTAssertFalse(vm.cleaningAgain.contains(row.id))
        let kept = try await exists(row.id)
        XCTAssertTrue(kept)
    }

    func testReloadWithoutTheRowClosesItsSheet() async throws {
        let (vm, streamer) = makeVM()
        let row = try await markedRow(vm)
        await pressed(vm, row.id, streamer, Self.holders)
        try await pool.write { try TerminalSessionQueries.clearDeleteRequested($0, id: row.id) }

        await vm.loadNotFullyCleaned(projectID: try XCTUnwrap(row.projectID))

        XCTAssertNil(vm.stopConfirmation)
    }

    func testListingRefusesResumeCleanUpAgainAndDeleteAnyway() async throws {
        let (vm, streamer) = makeVM()
        let row = try await markedRow(vm)
        let (task, listing) = await press(vm, row.id, streamer)

        do {
            try await vm.resume(row)
            XCTFail("no resume during the listing")
        } catch {
            XCTAssertEqual(error as? WorkbenchesViewModel.TargetStartError, .cleaningUp)
        }
        vm.cleanUpAgain(row.id)
        await vm.deleteAnyway(row.id)
        assertNothingQueued(vm, streamer)
        let marked = try await isMarked(row.id)
        XCTAssertTrue(marked, "still there and still marked")

        answer(listing, Self.holders)
        await task.value
        XCTAssertNotNil(vm.stopConfirmation)
    }

    func testHubDecisionDuringTheListingOpensNoSheet() async throws {
        // Closed elsewhere, told by the event.
        let (vm, streamer) = makeVM()
        let closed = try await markedRow(vm)
        let (first, firstListing) = await press(vm, closed.id, streamer)
        vm.dropClosedElsewhere(closed.id)
        firstListing.finish(status: 1, message: "session not found")
        await first.value
        XCTAssertNil(vm.stopConfirmation)
        XCTAssertNil(vm.notFullyCleaned[closed.id], "no mark")
        assertNothingQueued(vm, streamer)

        // Resumed elsewhere, seen only in the database; an empty list would
        // have queued it, a failed one marked it.
        for (index, status) in [Int32(0), 1].enumerated() {
            let (vm, streamer) = makeVM()
            let resumed = try await markedRow(vm)
            let (task, listing) = await press(vm, resumed.id, streamer)
            try await pool.write { try TerminalSessionQueries.clearDeleteRequested($0, id: resumed.id) }
            listing.send(Self.nothingRuns)
            listing.finish(status: status)
            await task.value
            XCTAssertNil(vm.stopConfirmation, "case \(index)")
            XCTAssertNil(vm.notFullyCleaned[resumed.id], "no mark, case \(index)")
            XCTAssertFalse(vm.notFullyCleanedRows.values.joined().contains { $0.id == resumed.id })
            assertNothingQueued(vm, streamer)
            let kept = try await exists(resumed.id)
            XCTAssertTrue(kept)
        }
    }

    // MARK: - Quit, relaunch, a dying command

    func testQuitDuringTheListingEndsIt() async throws {
        let (vm, streamer) = makeVM()
        let row = try await markedRow(vm)
        let before = vm.notFullyCleaned[row.id]
        let (task, listing) = await press(vm, row.id, streamer)

        await vm.stopAutoCleanupForQuit()
        await task.value

        XCTAssertEqual(listing.groupStopGraces, [.seconds(5)])
        XCTAssertNil(vm.stopConfirmation)
        XCTAssertEqual(vm.notFullyCleaned[row.id], before, "no new mark")
        await vm.stopAndCleanUp(row.id)
        XCTAssertEqual(streamer.listings.runs.count, 1, "a press after the quit began does nothing")
        assertNothingQueued(vm, streamer)
    }

    func testQuitWithTheSheetOpenStopsNothing() async throws {
        let (vm, streamer) = makeVM()
        let row = try await markedRow(vm)
        let opened = await pressed(vm, row.id, streamer, Self.holders)
        let sheet = try XCTUnwrap(opened)

        await vm.stopAutoCleanupForQuit()
        vm.confirmStop(sheet)
        await vm.autoCleanupIdle()

        assertNothingQueued(vm, streamer)
        let marked = try await isMarked(row.id)
        XCTAssertTrue(marked, "the next launch cleans it up")
    }

    func testQuitDuringTheRunDropsTheKeys() async throws {
        let (vm, streamer) = makeVM(then: [.success(CleanupFixture.applied)])
        let row = try await markedRow(vm)
        streamer.applies.holdsCalls = true
        let opened = await pressed(vm, row.id, streamer, Self.holders)
        vm.confirmStop(try XCTUnwrap(opened))
        await streamer.applies.untilHeld(1)

        await vm.stopAutoCleanupForQuit()
        await vm.autoCleanupIdle()

        XCTAssertEqual(streamer.applies.runs.last?.groupStopGraces, [.seconds(5)])
        XCTAssertTrue(vm.autoCleanupStopKeys.isEmpty)
        let marked = try await isMarked(row.id)
        XCTAssertTrue(marked)
    }

    /// A confirmed row whose cleanup has not started yet at the quit.
    func testQuitDropsTheKeysOfAWaitingRow() async throws {
        let (vm, streamer) = makeVM(then: [.success(CleanupFixture.applied)])
        let row = try await markedRow(vm)
        let cleanup = try XCTUnwrap(vm.sessionCleanup)
        let workbenchID = try XCTUnwrap(row.projectID)
        await pressed(vm, row.id, streamer, Self.holders)
        // The worker's first turn comes after this synchronous stretch.
        vm.confirmStop(try XCTUnwrap(vm.stopConfirmation))
        XCTAssertEqual(vm.autoCleanupStopKeys[row.id], Self.allKeys)

        await vm.stopAutoCleanupForQuit()

        XCTAssertTrue(vm.autoCleanupStopKeys.isEmpty)
        await vm.autoCleanupIdle()
        XCTAssertFalse(cleanup.isApplying(workbenchID: workbenchID))
        XCTAssertEqual(streamer.applies.runs.count, 1, "nothing starts after the quit")
    }

    func testRelaunchQueuesWithoutKeys() async throws {
        let (vm, streamer) = makeVM()
        let row = try await markedRow(vm)
        streamer.applies.holdsCalls = true
        let opened = await pressed(vm, row.id, streamer, Self.holders)
        vm.confirmStop(try XCTUnwrap(opened))
        await streamer.applies.untilHeld(1)
        await vm.stopAutoCleanupForQuit()
        await vm.autoCleanupIdle()

        let (next, nextStreamer) = makeVM()
        await next.requeueDeletingRowsAtLaunch()
        await next.autoCleanupIdle()

        XCTAssertEqual(nextStreamer.applies.runs.count, 1, "an ordinary cleanup")
        XCTAssertEqual(stopFlags(nextStreamer.applies.runs.first), [])
        XCTAssertNil(next.stopConfirmation)
        XCTAssertNotNil(next.notFullyCleaned[row.id])
    }

    func testCommandDyingAfterTheSignals() async throws {
        let (vm, streamer) = makeVM(then: [.failure(CLIRunnerError.nonZeroExit(code: 137, stderr: ""))])
        let row = try await markedRow(vm)
        let opened = await pressed(vm, row.id, streamer, Self.holders)
        vm.confirmStop(try XCTUnwrap(opened))
        await vm.autoCleanupIdle()

        let mark = try XCTUnwrap(vm.notFullyCleaned[row.id])
        XCTAssertTrue(mark.text.contains("137"), mark.text)
        XCTAssertFalse(mark.heldByProcess, "Clean Up Again is offered")
        XCTAssertTrue(vm.autoCleanupStopKeys.isEmpty)
        XCTAssertFalse(vm.cleaningAfterStop.contains(row.id))
    }
}

/// The two forms of the command apart: a listing (`--processes`) is a
/// scripted run the test answers by hand, an apply answers from its replies.
final class StopAndCleanUpStreamer: SessionCleanupStreaming {
    let listings = ScriptedCleanupStreamer()
    let applies: RepliedCleanupStreamer

    init(applies replies: [Result<Data, Error>]) {
        applies = RepliedCleanupStreamer(replies: replies)
    }

    func streamCleanup(args: [String], environment: [String: String]) throws -> SessionCleanupStream {
        args.contains("--processes")
            ? try listings.streamCleanup(args: args, environment: environment)
            : try applies.streamCleanup(args: args, environment: environment)
    }

    func finishAll() {
        listings.finishAll()
        applies.finishAll()
    }
}
