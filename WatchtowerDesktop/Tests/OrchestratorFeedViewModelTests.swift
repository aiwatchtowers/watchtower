import Foundation
import GRDB
import XCTest
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerInterface
import WatchtowerTestSupport

/// The project console's feed model (#2731 §4.2, §6.1): every gesture goes
/// out through its own dependency, and the clock is the test's.
@MainActor
final class OrchestratorFeedViewModelTests: XCTestCase {
    /// What the model's dependencies saw and answer; the test steers it.
    @MainActor
    private final class World {
        var snapshot = OrchestratorFeedViewModel.Snapshot.empty
        var reads = 0
        var readError: Error?
        var undos: [Int64] = []
        var undoResult = OrchestratorUndoResult(applied: true, text: "Handed #62 back to you.")
        var undoGate: CheckedContinuation<Void, Never>?
        var holdUndo = false
        var merged: [(Int64, Bool)] = []
        var mergedError: Error?
        var mergeSet = true
        var setupHeld = false
        var coachCalls: [(Int64, Bool)] = []
        var coachReason: String?
        var opened: [Int64] = []
        var liveSessions: Set<Int64> = []
        /// nil: the sessions could not be read.
        var sessionsRead = true
        var interrupted: [Int64: String] = [:]
        var interruptedError: Error?
        var interruptedCalls = 0
        var stamp: String?
        var stampCalls = 0
        var setupOpened = 0
        var turnRunning = false
        /// The turn-lock probe fails.
        var turnUnknown = false
        var paused = false
        var now: Date
        var waits: [Duration] = []

        init(now: Date) { self.now = now }
    }

    private var paths: [String] = []

    override func tearDown() {
        paths.forEach { TestDatabase.cleanup(path: $0) }
        paths = []
        super.tearDown()
    }

    private static let calendar: Calendar = {
        var calendar = Calendar(identifier: .gregorian)
        calendar.timeZone = .gmt
        return calendar
    }()

    nonisolated private static func date(_ text: String) -> Date { FeedStamp.parse(text)?.date ?? .distantPast }

    private func model(
        _ world: World,
        journal: WatchmanJournalViewModel? = nil,
        runner: FakeCLIRunner = FakeCLIRunner()
    ) throws -> OrchestratorFeedViewModel {
        let (pool, path) = try TestDatabase.createPool()
        paths.append(path)
        let deps = OrchestratorFeedViewModel.Deps(
            read: { [world] _ in
                let (snapshot, error) = await MainActor.run { () -> (OrchestratorFeedViewModel.Snapshot, Error?) in
                    world.reads += 1
                    return (world.snapshot, world.readError)
                }
                if let error { throw error }
                return snapshot
            },
            undo: { [world] id in
                let hold = await MainActor.run { () -> Bool in
                    world.undos.append(id)
                    return world.holdUndo
                }
                if hold {
                    await withCheckedContinuation { gate in
                        Task { @MainActor in world.undoGate = gate }
                    }
                }
                return await MainActor.run { world.undoResult }
            },
            clear: {},
            refresh: {},
            merged: { [world] id, anyway in
                let error = await MainActor.run { () -> Error? in
                    world.merged.append((id, anyway))
                    return world.mergedError
                }
                if let error { throw error }
            },
            mergeIsSet: { [world] in await world.mergeSet },
            setupHeld: { [world] in world.setupHeld },
            coach: { [world] id, accept in
                world.coachCalls.append((id, accept))
                return world.coachReason
            },
            openSession: { [world] id in
                world.opened.append(id)
                guard world.sessionsRead else { return .unread }
                return world.liveSessions.contains(id) ? .shown : .gone
            },
            openProjectSetup: { [world] in world.setupOpened += 1 },
            turnRuns: { [world] _ in world.turnUnknown ? .unknown : world.turnRunning ? .running : .idle },
            backgroundPaused: { [world] in world.paused },
            interrupted: { [world] _ in
                let (lines, error) = await MainActor.run { () -> ([Int64: String], Error?) in
                    world.interruptedCalls += 1
                    return (world.interrupted, world.interruptedError)
                }
                if let error { throw error }
                return lines
            },
            changeStamp: { [world] in
                await MainActor.run {
                    world.stampCalls += 1
                    return world.stamp
                }
            }
        )
        let journal = journal ?? WatchmanJournalViewModel { .init(nights: [], deciding: []) }
        // The test moves the clock itself: a wake never fires on its own, it
        // only ends when the model cancels it.
        let sleep: @Sendable (Duration) async -> Void = { [world] wait in
            await MainActor.run { world.waits.append(wait) }
            try? await Task.sleep(for: .seconds(86_400 * 365))
        }
        let now: () -> Date = { [world] in world.now }
        return OrchestratorFeedViewModel(
            workbenchID: 1, journal: journal, actions: AgentActionFeed(dbPool: pool, cliRunner: runner),
            deps: deps, now: now, calendar: Self.calendar, sleep: sleep)
    }

    // MARK: - Fixtures

    private func entry(
        _ id: String,
        _ kind: OrchestratorFeedEntry.Kind,
        at: String,
        fill: (inout OrchestratorFeedEntry) -> Void
    ) -> OrchestratorFeedEntry {
        var entry = OrchestratorFeedEntry(id: id, kind: kind, at: Self.date(at), sortKey: at + id)
        fill(&entry)
        return entry
    }

    private func action(
        _ id: Int64,
        at: String = "2026-12-10T10:00:00Z",
        tool: String = "hand_over",
        status: String = "applied",
        result: String = "{}",
        error: String = "",
        args: String = "{\"session_id\":62}",
        cleared: Bool = false,
        undo: OrchestratorActionUndo? = nil,
        interrupted: String? = nil
    ) -> OrchestratorFeedEntry {
        entry("action-\(id)", .action, at: at) {
            $0.action = OrchestratorActionEntry(
                actionID: id, tool: tool, argsJSON: args, reason: "asked", status: status, resultJSON: result,
                error: error, turnID: "turn-1", cleared: cleared, movedFrom: 0, undo: undo, interrupted: interrupted)
        }
    }

    private func message(_ id: Int64, at: String = "2026-12-10T10:00:00Z", role: String = "user") -> OrchestratorFeedEntry {
        entry("message-\(id)", .message, at: at) {
            $0.message = OrchestratorMessageEntry(messageID: id, role: role, text: "Stop the docs session",
                                                  status: "done", turnID: "turn-1")
        }
    }

    private func merge(_ id: Int64 = 50, at: String = "2026-12-10T10:30:00Z") -> OrchestratorFeedEntry {
        entry("merge-\(id)", .merge, at: at) {
            $0.merge = OrchestratorMergeEntry(
                itemID: id, sessionID: 62, targetID: 0, since: at,
                card: OrchestratorMergeCard(pr: 12, base: "main", branch: "feature/billing", title: "Billing",
                                            hasCI: true),
                ask: "")
        }
    }

    private func coach(_ id: Int64, at: String = "2026-12-10T08:00:00Z") -> OrchestratorFeedEntry {
        entry("coach-\(id)", .coach, at: at) {
            $0.coach = OrchestratorCoachEntry(proposalID: id, title: "Shorter briefs", why: "because", kind: "add",
                                              destination: "session")
        }
    }

    private func watchman(items: Int, at: String) -> OrchestratorFeedEntry {
        entry("watchman-62-\(at.prefix(10))", .watchman, at: at) {
            $0.watchman = OrchestratorWatchmanEntry(
                sessionID: 62, targetID: 0, sessionTitle: "Build billing", day: String(at.prefix(10)),
                items: (0..<items).map {
                    OrchestratorWatchmanItem(id: Int64(100 + $0), source: "item", at: at, kind: "ask",
                                             state: "done", outcome: "answered", question: "Use EUR?", choice: "yes",
                                             rationale: "", parkReason: "", unsure: false, feedback: "", decision: "", why: "")
                })
        }
    }

    private func world(_ entries: [OrchestratorFeedEntry], now: String = "2026-12-10T12:00:00Z") -> World {
        let world = World(now: Self.date(now))
        world.snapshot = .init(entries: entries, now: nil, conversationID: 5)
        return world
    }

    // MARK: - Twin items

    func testOKWritesFeedback() async throws {
        let writes = WriteLog()
        var actions = WatchmanJournalViewModel.Actions.none
        actions.write = { write in await writes.add(write); return true }
        let item = WatchmanItem(id: 30, workbenchID: 1, sessionID: 62, kind: "ask", question: "Use EUR?",
                                choice: "yes", unsure: true, createdAt: Self.date("2026-12-10T09:30:00Z"))
        let journal = WatchmanJournalViewModel(
            read: { .init(nights: [WatchmanNight(date: Self.date("2026-12-10T00:00:00Z"), decided: [item])], deciding: []) },
            now: { Self.date("2026-12-10T12:00:00Z") }, calendar: Self.calendar, actions: actions)
        let vm = try model(world([]), journal: journal)
        XCTAssertEqual(journal.scope, 1, "the console's journal shows its own workbench")
        await journal.load()
        XCTAssertEqual(journal.feedState(30)?.canJudge, true)

        await vm.ok(30)
        let written = await writes.all
        XCTAssertEqual(written, [.ok(30)])
    }

    /// A check nobody ran is cleared from the console (the Inbox no longer lists checks).
    func testCheckNobodyRanOffersMarkDone() async throws {
        let writes = WriteLog()
        var actions = WatchmanJournalViewModel.Actions.none
        actions.write = { write in await writes.add(write); return true }
        let check = WatchmanItem(id: 31, workbenchID: 1, sessionID: 62, kind: "check", question: "Run the e2e?",
                                 unsure: false, createdAt: Self.date("2026-12-10T09:30:00Z"))
        let journal = WatchmanJournalViewModel(
            read: { .init(nights: [WatchmanNight(date: Self.date("2026-12-10T00:00:00Z"), checks: [check])], deciding: []) },
            now: { Self.date("2026-12-10T12:00:00Z") }, calendar: Self.calendar, actions: actions)
        let vm = try model(world([]), journal: journal)
        await journal.load()
        XCTAssertEqual(journal.feedState(31)?.canMarkDone, true)

        await vm.markDone(31)
        let written = await writes.all
        XCTAssertEqual(written, [.checkDone(31)])
    }

    /// A Mark done the write refused says so under its item.
    func testMarkDoneFailureShowsUnderTheItem() async throws {
        var actions = WatchmanJournalViewModel.Actions.none
        actions.write = { _ in throw CocoaError(.fileWriteNoPermission) }
        let check = WatchmanItem(id: 31, workbenchID: 1, sessionID: 62, kind: "check", question: "Run the e2e?",
                                 unsure: false, createdAt: Self.date("2026-12-10T09:30:00Z"))
        let journal = WatchmanJournalViewModel(
            read: { .init(nights: [WatchmanNight(date: Self.date("2026-12-10T00:00:00Z"), checks: [check])], deciding: []) },
            now: { Self.date("2026-12-10T12:00:00Z") }, calendar: Self.calendar, actions: actions)
        let vm = try model(world([]), journal: journal)
        await journal.load()
        await vm.markDone(31)
        XCTAssertNotNil(vm.itemError(31))
    }

    // MARK: - Confirm

    func testConfirmUsesActionFeed() async throws {
        let runner = FakeCLIRunner()
        let held = action(20, tool: "stop_session", status: "pending", args: "{\"session_id\":63}")
        let vm = try model(world([held]), runner: runner)
        await vm.reload()
        XCTAssertEqual(vm.line(try XCTUnwrap(held.action)).mark, .confirm)

        await vm.confirm(try XCTUnwrap(held.action))
        await vm.cancel(try XCTUnwrap(held.action))
        let digest = AgentActionFeed.argsSHA256("{\"session_id\":63}")
        XCTAssertTrue(runner.invocations.contains(["actions", "approve", "20", "--args-sha256", digest, "--json"]),
                      "\(runner.invocations)")
        XCTAssertTrue(runner.invocations.contains { $0.starts(with: ["actions", "reject", "20"]) })
        XCTAssertFalse(runner.invocations.joined().joined().contains("orchestrator.confirm"))
    }

    // MARK: - The owner's merge card

    func testIMergedItCallsWatchmanMerged() async throws {
        let world = world([merge()])
        let vm = try model(world)
        await vm.reload()
        let card = try XCTUnwrap(world.snapshot.entries.first?.merge)
        await vm.merged(card, anyway: false)
        await vm.merged(card, anyway: true)
        XCTAssertEqual(world.merged.map(\.0), [50, 50])
        XCTAssertEqual(world.merged.map(\.1), [false, true])
        XCTAssertNil(vm.mergeErrors[50])
    }

    func testMergedRefusalStaysUntilTheReadDropsTheCard() async throws {
        let world = world([merge(), merge(51)])
        world.mergedError = TowerWriteError("The item changed.", code: .changed)
        let vm = try model(world)
        await vm.reload()
        await vm.merged(try XCTUnwrap(world.snapshot.entries.first?.merge), anyway: false)
        // Go keeps the card when the item changed under it: the reread decides, the refusal is shown.
        XCTAssertEqual(vm.days.flatMap(\.entries).map(\.id), ["merge-50", "merge-51"])
        XCTAssertEqual(vm.mergeErrors[50], "The item changed.")

        world.mergedError = TowerWriteError("The daemon is not running.")
        await vm.merged(try XCTUnwrap(world.snapshot.entries.last?.merge), anyway: false)
        XCTAssertEqual(vm.mergeErrors[51], "The daemon is not running.")

        // The read no longer holds card 50: its error goes with it.
        world.snapshot.entries.removeFirst()
        await vm.reload()
        XCTAssertEqual(vm.days.flatMap(\.entries).map(\.id), ["merge-51"])
        XCTAssertNil(vm.mergeErrors[50])
        XCTAssertEqual(vm.mergeErrors[51], "The daemon is not running.")
    }

    // MARK: - Undo

    func testUndoLinkAppliesAtOnce() async throws {
        let until = "2026-12-10T12:10:00Z"
        let handOver = action(21, result: "{\"line\":\"Handed #62 to Watchman\",\"undo_until\":\"\(until)\"}",
                              undo: OrchestratorActionUndo(kind: "hand_over", undoneAt: ""))
        let takeBack = action(22, tool: "take_back",
                              result: "{\"line\":\"Took #62 back\",\"undo_until\":\"\(until)\"}",
                              undo: OrchestratorActionUndo(kind: "take_back", undoneAt: ""))
        let world = world([handOver, takeBack])
        let vm = try model(world)
        await vm.reload()
        for entry in [handOver, takeBack] {
            let line = vm.line(try XCTUnwrap(entry.action))
            XCTAssertEqual(line.undo, .available)
            XCTAssertNotEqual(line.mark, .confirm, "an undo never asks")
        }

        await vm.undo(21)
        world.undoResult = OrchestratorUndoResult(applied: true, text: "Handed #62 to Watchman again.")
        await vm.undo(22)
        XCTAssertEqual(world.undos, [21, 22], "both directions apply at once")
        XCTAssertEqual(vm.line(try XCTUnwrap(handOver.action)).undoNote, "Handed #62 back to you.")
        XCTAssertEqual(vm.line(try XCTUnwrap(takeBack.action)).undoNote, "Handed #62 to Watchman again.")

        // Another action of the chat runs: Go queues the undo; the link reads Undoing… until it lands.
        world.holdUndo = true
        let pressed = Task { await vm.undo(21) }
        while world.undoGate == nil { await Task.yield() }
        XCTAssertEqual(vm.line(try XCTUnwrap(handOver.action)).undo, .undoing)
        let reads = world.reads
        await vm.undo(21)
        XCTAssertEqual(world.undos, [21, 22, 21], "a second press while undoing sends nothing")
        XCTAssertEqual(world.reads, reads)
        world.undoGate?.resume()
        await pressed.value
        XCTAssertEqual(vm.line(try XCTUnwrap(handOver.action)).undo, .available)
    }

    func testTakeBackUndoLinkExpires() async throws {
        let takeBack = action(22, tool: "take_back",
                              result: "{\"line\":\"Took #62 back\",\"undo_until\":\"2026-12-10T12:05:00Z\"}",
                              undo: OrchestratorActionUndo(kind: "take_back", undoneAt: ""))
        let world = world([takeBack])
        let vm = try model(world)
        await vm.reload()
        XCTAssertEqual(vm.line(try XCTUnwrap(takeBack.action)).undo, .available)
        while world.waits.isEmpty { await Task.yield() }
        XCTAssertEqual(world.waits.last, .seconds(300), "the model wakes at undo_until, not at midnight")

        let reads = world.reads
        world.now = Self.date("2026-12-10T12:05:00Z")
        vm.clockDidChange()
        XCTAssertEqual(vm.line(try XCTUnwrap(takeBack.action)).undo, .none)
        XCTAssertEqual(world.reads, reads, "the link goes on the clock, with no new record read")
        XCTAssertTrue(world.undos.isEmpty)
        vm.stop()
    }

    // MARK: - Setup card, composer

    func testSetupCardUntilMergeSet() async throws {
        let world = world([])
        world.mergeSet = false
        let vm = try model(world)
        await vm.reload()
        XCTAssertTrue(vm.showsSetupCard)
        world.mergeSet = true
        await vm.reload()
        XCTAssertFalse(vm.showsSetupCard)
    }

    func testSetupCardStaysWhileItHoldsAFailedSave() async throws {
        let world = world([])
        world.mergeSet = false
        let vm = try model(world)
        await vm.reload()
        // The Save stored who merges, then failed on the goal.
        world.mergeSet = true
        world.setupHeld = true
        await vm.reload()
        XCTAssertTrue(vm.showsSetupCard, "the failed Save's line keeps the card mounted")
        world.setupHeld = false
        XCTAssertFalse(vm.showsSetupCard)
    }

    func testComposerDisabledWhileTurnRuns() async throws {
        let world = world([])
        let vm = try model(world)
        await vm.reload()
        XCTAssertFalse(vm.composerDisabled)
        // The phone's turn holds the chat's turn lock: the Mac's field waits.
        world.turnRunning = true
        vm.followTurn()
        XCTAssertTrue(vm.composerDisabled)
        world.turnRunning = false
        await vm.reload()
        XCTAssertFalse(vm.composerDisabled)
    }

    /// Decision #81: a failed probe keeps the composer off after a running turn, and the console's next tick probes
    /// again with no commit in between, so a later idle read turns it back on: never off for good.
    func testAnUnknownTurnIsProbedAgainOnTheNextTick() async throws {
        let world = world([])
        world.stamp = "1-0"
        let vm = try model(world)
        await vm.reload()
        world.turnRunning = true
        await vm.tick()
        XCTAssertTrue(vm.composerDisabled)
        world.turnUnknown = true
        await vm.tick()
        await vm.tick()
        XCTAssertTrue(vm.composerDisabled, "unknown is not idle: the composer stays as it was")
        world.turnUnknown = false
        world.turnRunning = false
        await vm.tick()
        XCTAssertFalse(vm.composerDisabled, "the next probe that reads idle turns it back on")
    }

    func testClearedActionsFolded() async throws {
        let held = action(19, at: "2026-12-10T09:00:00Z", tool: "stop_session", status: "pending", cleared: true)
        let vm = try model(world([held, action(20, cleared: true), action(21), message(10)]))
        await vm.reload()
        let today = try XCTUnwrap(vm.days.last)
        XCTAssertEqual(today.cleared.map(\.id), ["action-20"])
        XCTAssertEqual(today.entries.map(\.id), ["action-19", "action-21", "message-10"],
                       "a held call of a cleared chat keeps its Confirm card in the day")
        XCTAssertEqual(OrchestratorFeedViewModel.clearedTitle, "Earlier actions (chat cleared)")
    }

    // MARK: - Now and failures

    func testNowStaleBannerUnderTheBody() async throws {
        let world = world([])
        world.snapshot.now = OrchestratorNowRow(body: "Billing is in review.", trigger: "a session finished",
                                                builtAt: Self.date("2026-12-10T11:40:00Z"), error: "quota")
        world.paused = true
        let vm = try model(world)
        await vm.reload()
        let card = vm.nowCard
        XCTAssertEqual(card.header, "Now · 11:40, a session finished")
        XCTAssertEqual(card.banner, "Summary from 11:40 — could not refresh (quota). The feed below is live.")
        XCTAssertTrue(card.bannerIsError, "a failed build outranks the paused line")
        XCTAssertEqual(card.body, "Billing is in review.")
    }

    func testNowOlderThanTheFeedSaysSo() async throws {
        let world = world([watchman(items: 1, at: "2026-12-10T11:50:00Z")])
        world.snapshot.now = OrchestratorNowRow(body: "Billing is in review.", trigger: "",
                                                builtAt: Self.date("2026-12-10T11:40:00Z"), error: nil,
                                                newestEvent: Self.date("2026-12-10T11:50:00Z"))
        let vm = try model(world)
        await vm.reload()
        XCTAssertEqual(vm.nowCard.banner, "Summary from 11:40 — the feed below has newer events. Refresh to update.")
        XCTAssertFalse(vm.nowCard.bannerIsError)

        world.snapshot.now = OrchestratorNowRow(body: "Billing is in review.", trigger: "",
                                                builtAt: Self.date("2026-12-10T11:55:00Z"), error: nil,
                                                newestEvent: Self.date("2026-12-10T11:50:00Z"))
        await vm.reload()
        XCTAssertNil(vm.nowCard.banner, "built after the newest event: current")
    }

    /// An event in the build's own second is newer (Go's NowDue compares
    /// `julianday(at) >= julianday(since)`): Now may not have seen it.
    func testNowEventInTheBuildSecondIsStale() async throws {
        let world = world([watchman(items: 1, at: "2026-12-10T11:40:00Z")])
        world.snapshot.now = OrchestratorNowRow(body: "Billing is in review.", trigger: "",
                                                builtAt: Self.date("2026-12-10T11:40:00Z"), error: nil,
                                                newestEvent: Self.date("2026-12-10T11:40:00Z"))
        let vm = try model(world)
        await vm.reload()
        XCTAssertEqual(vm.nowCard.banner, "Summary from 11:40 — the feed below has newer events. Refresh to update.")
    }

    /// §6.4: Now is stale by the events that rebuild it, not by the feed's
    /// newest line. A chat turn or a coach card after the build leaves it
    /// current; a chat's move_target (a target moved) makes it stale.
    func testNowStaleFollowsItsOwnEvents() async throws {
        let world = world([watchman(items: 1, at: "2026-12-10T11:30:00Z"),
                           message(5, at: "2026-12-10T11:50:00Z"),
                           message(6, at: "2026-12-10T11:51:00Z", role: "assistant"),
                           coach(7, at: "2026-12-10T11:53:00Z")])
        world.snapshot.now = OrchestratorNowRow(body: "Billing is in review.", trigger: "",
                                                builtAt: Self.date("2026-12-10T11:40:00Z"), error: nil,
                                                newestEvent: Self.date("2026-12-10T11:30:00Z"))
        let vm = try model(world)
        await vm.reload()
        XCTAssertNil(vm.nowCard.banner, "a chat turn or a coach card is not a newer event for Now")

        world.snapshot.entries.append(action(21, at: "2026-12-10T11:55:00Z", tool: "move_target"))
        world.snapshot.now = OrchestratorNowRow(body: "Billing is in review.", trigger: "",
                                                builtAt: Self.date("2026-12-10T11:40:00Z"), error: nil,
                                                newestEvent: Self.date("2026-12-10T11:55:00Z"))
        await vm.reload()
        XCTAssertEqual(vm.nowCard.banner, "Summary from 11:40 — the feed below has newer events. Refresh to update.",
                       "the chat moved a target: Now is behind")
    }

    func testNowPausedKeepsRefresh() async throws {
        let world = world([])
        world.snapshot.now = OrchestratorNowRow(body: "Billing is in review.", trigger: "",
                                                builtAt: Self.date("2026-12-10T11:40:00Z"), error: nil)
        world.paused = true
        let vm = try model(world)
        await vm.reload()
        XCTAssertEqual(vm.nowCard.banner, "paused — Refresh to update")
        XCTAssertFalse(vm.nowCard.bannerIsError)
        // D16: Refresh still works while paused.
        let reads = world.reads
        await vm.refreshNow()
        XCTAssertGreaterThan(world.reads, reads)
        XCTAssertNil(vm.refreshError)
    }

    func testNowMissingOrEmptyKeepsTheCard() async throws {
        let world = world([])
        let vm = try model(world)
        await vm.reload()
        XCTAssertEqual(vm.nowCard, OrchestratorNowCard(body: "", header: "Now", banner: nil, bannerIsError: false))

        // The first build failed: no body, no time, the banner still says why.
        world.snapshot.now = OrchestratorNowRow(body: "", trigger: "", builtAt: nil, error: "Claude limit")
        await vm.reload()
        XCTAssertEqual(vm.nowCard.body, "")
        XCTAssertEqual(vm.nowCard.banner, "Could not refresh (Claude limit). The feed below is live.")
    }

    func testInterruptedHasNoTryAgain() async throws {
        let cut = action(23, tool: "stop_session", status: "failed", error: OrchestratorFeedQueries.interruptedReason,
                         interrupted: "The Mac quit during the call.")
        let world = world([cut])
        let vm = try model(world)
        await vm.reload()
        let line = vm.line(try XCTUnwrap(cut.action))
        XCTAssertEqual(line.mark, .failed)
        XCTAssertEqual(line.text, "Interrupted — result unknown.")
        XCTAssertEqual(line.detail, "The Mac quit during the call.")
        XCTAssertFalse(line.offersTryAgain)
        XCTAssertEqual(world.interruptedCalls, 0, "a line the read carries is not asked for")
    }

    func testInterruptedLineFollowsGo() async throws {
        let cut = action(23, tool: "stop_session", status: "failed", error: OrchestratorFeedQueries.interruptedReason)
        let quiet = action(24, tool: "say", status: "failed", error: OrchestratorFeedQueries.interruptedReason)
        let world = world([cut, quiet])
        world.interrupted = [23: "Now: no session on #63 since the call."]
        let vm = try model(world)
        await vm.reload()
        XCTAssertEqual(vm.line(try XCTUnwrap(cut.action)).detail, "Now: no session on #63 since the call.")
        XCTAssertNil(vm.line(try XCTUnwrap(quiet.action)).detail, "nothing to read: no detail")

        // The state moved on: the next reread shows Go's new answer.
        world.interrupted = [23: "Now: session 70 on #63 since the call."]
        await vm.reload()
        XCTAssertEqual(world.interruptedCalls, 2, "every reread asks again")
        XCTAssertEqual(vm.line(try XCTUnwrap(cut.action)).detail, "Now: session 70 on #63 since the call.")

        // The tower does not answer: a line already read stays, a new one
        // gets Go's own words for an unreadable state.
        let later = action(25, tool: "stop_session", status: "failed", error: OrchestratorFeedQueries.interruptedReason)
        world.snapshot.entries.append(later)
        world.interruptedError = TowerWriteError("The daemon is not running.")
        await vm.reload()
        XCTAssertEqual(vm.line(try XCTUnwrap(later.action)).detail, "What it left could not be read")
        XCTAssertEqual(vm.line(try XCTUnwrap(cut.action)).detail, "Now: session 70 on #63 since the call.")

        // It answers again: the unreadable line recovers.
        world.interruptedError = nil
        world.interrupted[25] = "Now: #63 is stopped."
        await vm.reload()
        XCTAssertEqual(vm.line(try XCTUnwrap(later.action)).detail, "Now: #63 is stopped.")
    }

    func testTickReadsOnlyAfterACommit() async throws {
        let world = world([])
        world.stamp = "1-0"
        let vm = try model(world)
        await vm.reload()
        let reads = world.reads
        await vm.tick()
        await vm.tick()
        XCTAssertEqual(world.reads, reads, "no commit since: nothing is read")
        world.turnRunning = true
        await vm.tick()
        XCTAssertTrue(vm.composerDisabled, "the turn is followed on every tick")
        world.stamp = "2-0"
        await vm.tick()
        XCTAssertEqual(world.reads, reads + 1)
        world.stamp = nil
        await vm.tick()
        await vm.tick()
        XCTAssertEqual(world.reads, reads + 3, "an unknown stamp reads every time")
    }

    func testTickRereadsAfterMidnightWithoutACommit() async throws {
        let world = world([], now: "2026-12-10T23:59:00Z")
        world.stamp = "1-0"
        let vm = try model(world)
        await vm.reload()
        let reads = world.reads
        world.now = Self.date("2026-12-11T00:01:00Z")
        await vm.tick()
        XCTAssertEqual(world.reads, reads + 1, "a new day moves the window: read it")
        await vm.tick()
        XCTAssertEqual(world.reads, reads + 1)
    }

    func testTickRetriesAFailedRead() async throws {
        let world = world([])
        world.stamp = "1-0"
        let vm = try model(world)
        await vm.reload()
        // A reread at the same stamp (Refresh, a turn ending) fails.
        world.readError = TowerWriteError("disk I/O error")
        await vm.reload()
        XCTAssertNotNil(vm.loadError)
        world.readError = nil
        let reads = world.reads
        await vm.tick()
        XCTAssertEqual(world.reads, reads + 1, "no commit since, but the last read failed: read again")
        XCTAssertNil(vm.loadError)
    }

    func testReloadLoadsTheJournal() async throws {
        let item = WatchmanItem(id: 30, workbenchID: 1, sessionID: 62, kind: "ask", question: "Use EUR?",
                                choice: "yes", unsure: true, createdAt: Self.date("2026-12-10T09:30:00Z"))
        let journal = WatchmanJournalViewModel(
            read: { .init(nights: [WatchmanNight(date: Self.date("2026-12-10T00:00:00Z"), decided: [item])], deciding: []) },
            now: { Self.date("2026-12-10T12:00:00Z") }, calendar: Self.calendar, actions: .none)
        let vm = try model(world([]), journal: journal)
        XCTAssertNil(journal.feedState(30))
        await vm.reload()
        XCTAssertEqual(journal.feedState(30)?.canJudge, true, "OK / Correct… render from the console's own read")
    }

    // MARK: - Coach, sessions, setup edits

    func testCoachAcceptAndDecline() async throws {
        let world = world([coach(60), coach(61)])
        let vm = try model(world)
        await vm.reload()
        await vm.decideCoach(try XCTUnwrap(world.snapshot.entries[0].coach), accept: true)
        XCTAssertNil(vm.coachErrors[60], "a decision that landed shows no reason")
        XCTAssertEqual(vm.days.flatMap(\.entries).map(\.id), ["coach-61"])

        world.coachReason = "The proposal was already declined."
        await vm.decideCoach(try XCTUnwrap(world.snapshot.entries[1].coach), accept: false)
        XCTAssertEqual(world.coachCalls.map(\.0), [60, 61], "each gesture is called once")
        XCTAssertEqual(world.coachCalls.map(\.1), [true, false])
        XCTAssertEqual(vm.days.flatMap(\.entries).map(\.id), ["coach-61"], "a failure keeps the card")
        XCTAssertEqual(vm.coachErrors[61], "The proposal was already declined.")
    }

    func testOpenSessionLink() async throws {
        let stop = action(20, tool: "stop_session", result: "{\"line\":\"Stopped #63\",\"session_id\":63}")
        let world = world([stop])
        world.liveSessions = [62]
        let vm = try model(world)
        await vm.reload()
        XCTAssertEqual(vm.line(try XCTUnwrap(stop.action)).session, 63)
        await vm.openSession(62)
        XCTAssertNil(vm.notice)
        await vm.openSession(63)
        XCTAssertEqual(vm.notice, "That session no longer exists.")
        // The sessions could not be read: nothing is called gone.
        world.sessionsRead = false
        await vm.openSession(64)
        XCTAssertNil(vm.notice)
        XCTAssertEqual(world.opened, [62, 63, 64])
    }

    func testSessionGroupHeader() async throws {
        let item = WatchmanItem(id: 101, workbenchID: 1, sessionID: 62, kind: "ask", question: "Use EUR?",
                                choice: "yes", unsure: true, createdAt: Self.date("2026-12-10T09:30:00Z"))
        let journal = WatchmanJournalViewModel(
            read: { .init(nights: [WatchmanNight(date: Self.date("2026-12-10T00:00:00Z"), decided: [item])], deciding: []) },
            now: { Self.date("2026-12-10T12:00:00Z") }, calendar: Self.calendar, actions: .none)
        var group = watchman(items: 3, at: "2026-12-10T11:40:00Z")
        group.watchman?.items[0].at = "2026-12-10T09:05:00Z"
        group.watchman?.items[2].outcome = "parked"
        group.watchman?.items[2].parkReason = "merging into main is yours"
        let vm = try model(world([group]), journal: journal)
        await vm.reload()
        let header = try XCTUnwrap(vm.group(group))
        XCTAssertEqual(header.title, "#62 Build billing")
        XCTAssertEqual(header.summary, "Watchman decided 2 · 1 unsure · parked — merging into main is yours")
        XCTAssertEqual(header.span, "09:05–11:40")
        XCTAssertTrue(header.parked)
        XCTAssertTrue(header.isExpanded, "an item still to judge opens the group")
        XCTAssertEqual(header.items.map(\.id), ["item-100", "item-101", "item-102"])
        XCTAssertEqual(header.items[1].state?.canJudge, true)

        vm.toggleGroup(group)
        XCTAssertEqual(vm.group(group)?.isExpanded, false)

        let settled = watchman(items: 1, at: "2026-12-10T11:40:00Z")
        XCTAssertEqual(vm.group(settled)?.span, "11:40")
        XCTAssertEqual(vm.group(settled)?.isExpanded, false, "nothing to judge: folded")
    }

    /// A queued item is not a decision: not counted as decided, and an
    /// unsure one offers no OK / Correct… (the write would refuse it).
    func testQueuedItemIsNotDecided() async throws {
        let queued = WatchmanItem(id: 101, workbenchID: 1, sessionID: 62, kind: "ask", state: "queued", outcome: "",
                                  question: "Use EUR?", unsure: true, createdAt: Self.date("2026-12-10T09:30:00Z"))
        let journal = WatchmanJournalViewModel(
            read: { .init(nights: [WatchmanNight(date: Self.date("2026-12-10T00:00:00Z"), decided: [queued])], deciding: []) },
            now: { Self.date("2026-12-10T12:00:00Z") }, calendar: Self.calendar, actions: .none)
        var group = watchman(items: 2, at: "2026-12-10T11:40:00Z")
        group.watchman?.items[1].state = "queued"
        group.watchman?.items[1].outcome = ""
        let vm = try model(world([group]), journal: journal)
        await vm.reload()
        let header = try XCTUnwrap(vm.group(group))
        // Journalled unsure, but no decision yet: "unsure" counts among the decided only (the phone's rule too).
        XCTAssertEqual(header.summary, "Watchman decided 1")
        XCTAssertEqual(header.items[1].state?.canJudge, false)
    }

    /// A decision the twin logged (session_decisions: no state) counts as
    /// decided; it is not judged (no OK / Correct).
    func testLoggedDecisionCountsAsDecided() async throws {
        var group = watchman(items: 1, at: "2026-12-10T11:40:00Z")
        group.watchman?.items.append(OrchestratorWatchmanItem(
            id: 7, source: "decision", at: "2026-12-10T11:41:00Z", kind: "", state: "", outcome: "",
            question: "", choice: "", rationale: "", parkReason: "", unsure: false, feedback: "", decision: "Keep EUR", why: "Billing is EUR"))
        let vm = try model(world([group]))
        await vm.reload()
        let header = try XCTUnwrap(vm.group(group))
        XCTAssertEqual(header.summary, "Watchman decided 2")
        XCTAssertNil(header.items[1].state, "a logged decision is not judged")
    }

    /// A stall's park is journalled unsure (D43) but is no decision: it is not counted unsure.
    func testParkedItemIsNotCountedUnsure() async throws {
        let parked = WatchmanItem(id: 100, workbenchID: 1, sessionID: 62, kind: "ask", outcome: "parked",
                                  unsure: true, parkReason: "the agent stopped",
                                  createdAt: Self.date("2026-12-10T09:30:00Z"))
        let journal = WatchmanJournalViewModel(
            read: { .init(nights: [WatchmanNight(date: Self.date("2026-12-10T00:00:00Z"), waiting: [parked])], deciding: []) },
            now: { Self.date("2026-12-10T12:00:00Z") }, calendar: Self.calendar, actions: .none)
        var group = watchman(items: 1, at: "2026-12-10T11:40:00Z")
        group.watchman?.items[0].outcome = "parked"
        group.watchman?.items[0].parkReason = "the agent stopped"
        group.watchman?.items[0].unsure = true
        let vm = try model(world([group]), journal: journal)
        await vm.reload()
        XCTAssertEqual(try XCTUnwrap(vm.group(group)).summary, "parked — the agent stopped")
    }

    /// A group with no session names its target as one, not as a session number.
    func testTargetOnlyGroupSaysTarget() async throws {
        var group = watchman(items: 1, at: "2026-12-10T11:40:00Z")
        group.watchman?.sessionID = 0
        group.watchman?.targetID = 42
        group.watchman?.sessionTitle = "Billing"
        let vm = try model(world([group]))
        await vm.reload()
        XCTAssertEqual(try XCTUnwrap(vm.group(group)).title, "target #42 Billing")
    }

    /// A failed or cut-off reply says so under its text.
    func testFailedReplyHasANote() {
        func message(_ role: String, _ status: String) -> OrchestratorMessageEntry {
            OrchestratorMessageEntry(messageID: 1, role: role, text: "Partly", status: status, turnID: "t")
        }
        XCTAssertEqual(OrchestratorFeedViewModel.messageNote(message("assistant", "error")),
                       OrchestratorFeedViewModel.answerFailed)
        XCTAssertEqual(OrchestratorFeedViewModel.messageNote(message("assistant", "partial")),
                       OrchestratorFeedViewModel.answerCut)
        XCTAssertNil(OrchestratorFeedViewModel.messageNote(message("assistant", "complete")))
        XCTAssertNil(OrchestratorFeedViewModel.messageNote(message("user", "error")))
    }

    /// A reply still streaming has a `partial` row: it is not "cut off" while its turn runs. An older partial is.
    func testStreamingReplyIsNotCutOff() async throws {
        func reply(_ id: Int64, _ status: String, at: String) -> OrchestratorFeedEntry {
            entry("message-\(id)", .message, at: at) {
                $0.message = OrchestratorMessageEntry(messageID: id, role: "assistant", text: "Part", status: status, turnID: "t\(id)")
            }
        }
        let older = reply(2, "partial", at: "2026-12-10T10:01:00Z")
        let streaming = reply(4, "partial", at: "2026-12-10T10:03:00Z")
        let world = world([message(1), older, message(3, at: "2026-12-10T10:02:00Z"), streaming])
        world.turnRunning = true
        let vm = try model(world)
        await vm.reload()
        vm.followTurn()
        XCTAssertNil(vm.note(try XCTUnwrap(streaming.message)), "the running turn's reply is still coming")
        XCTAssertEqual(vm.note(try XCTUnwrap(older.message)), OrchestratorFeedViewModel.answerCut)
        world.turnRunning = false
        vm.followTurn()
        XCTAssertEqual(vm.note(try XCTUnwrap(streaming.message)), OrchestratorFeedViewModel.answerCut, "the turn ended part-way")
    }

    /// Decision #81: a turn-lock probe that fails says nothing: a reply streaming from the phone is not taken for
    /// one cut off, and is not labelled so once the probe reads the running turn again.
    func testAFailedTurnProbeDoesNotCutTheStreamingReply() async throws {
        let streaming = entry("message-2", .message, at: "2026-12-10T10:01:00Z") {
            $0.message = OrchestratorMessageEntry(messageID: 2, role: "assistant", text: "Part", status: "partial", turnID: "t2")
        }
        let world = world([message(1), streaming])
        world.turnUnknown = true
        let vm = try model(world)
        await vm.reload()
        vm.followTurn()
        XCTAssertNil(vm.note(try XCTUnwrap(streaming.message)), "unknown is not idle")
        world.turnUnknown = false
        world.turnRunning = true
        vm.followTurn()
        XCTAssertNil(vm.note(try XCTUnwrap(streaming.message)), "the phone's turn still streams it")
        world.turnRunning = false
        vm.followTurn()
        XCTAssertEqual(vm.note(try XCTUnwrap(streaming.message)), OrchestratorFeedViewModel.answerCut, "the turn ended part-way")
    }

    /// A reply cut off while no turn ran keeps its note when the owner sends
    /// again: the composer goes off before the new turn's rows exist, so the
    /// cut reply is still the newest one then.
    func testCutReplyKeepsItsNoteWhenTheNextSendStarts() async throws {
        let cut = entry("message-2", .message, at: "2026-12-10T10:01:00Z") {
            $0.message = OrchestratorMessageEntry(messageID: 2, role: "assistant", text: "Part", status: "partial", turnID: "t2")
        }
        let world = world([message(1), cut])
        let vm = try model(world)
        await vm.reload()
        vm.followTurn()
        XCTAssertEqual(vm.note(try XCTUnwrap(cut.message)), OrchestratorFeedViewModel.answerCut)
        world.turnRunning = true
        vm.followTurn()
        XCTAssertEqual(vm.note(try XCTUnwrap(cut.message)), OrchestratorFeedViewModel.answerCut,
                       "the next send's turn does not hide the earlier cut reply")
    }

    func testOwnerBubbleStaysInTheColumn() {
        XCTAssertEqual(OrchestratorMessageView.bubbleWidth(500), 350)
        XCTAssertEqual(OrchestratorMessageView.bubbleWidth(1_400), ProjectConsoleView.maxWidth * 0.7)
    }

    func testConfirmCardShowsReadableArgs() {
        XCTAssertEqual(OrchestratorFeedViewModel.argsLines("{\"session_id\":63,\"text\":\"Stop now\"}"),
                       ["session id: 63", "text: Stop now"])
        XCTAssertEqual(OrchestratorFeedViewModel.argsLines(""), [])
        // An undo's setting change reads as "key: from → value" ("" = the default).
        XCTAssertEqual(OrchestratorFeedViewModel.argsLines(
            "{\"action_id\":7,\"setting\":{\"key\":\"auto_merge\",\"from\":\"all\",\"value\":\"\"}}"),
                       ["action id: 7", "auto merge: all → default"])
    }

    func testSetupEditShowsDiff() async throws {
        let result = "{\"line\":\"Changed who merges\",\"diff\":\"- you merge\\n+ merge into main\"}"
        let edit = action(24, tool: "edit_setup", result: result, args: "{}")
        let undone = action(25, tool: "edit_setup", result: result, args: "{}",
                            undo: OrchestratorActionUndo(kind: "setup", undoneAt: "2026-12-10T11:00:00Z"))
        let vm = try model(world([edit, undone]))
        await vm.reload()
        let line = vm.line(try XCTUnwrap(edit.action))
        XCTAssertEqual(line.text, "Changed who merges")
        XCTAssertEqual(line.diff, "- you merge\n+ merge into main")
        let undoneLine = vm.line(try XCTUnwrap(undone.action))
        XCTAssertEqual(undoneLine.diff, "- you merge\n+ merge into main", "an undone edit keeps its diff")
        XCTAssertEqual(undoneLine.undo, .undone)
        XCTAssertEqual(undoneLine.undoneMark, "Undone", "a stored undo with no note of this run still shows")
        XCTAssertNil(line.undoneMark)
    }

    func testJournalFailureShowsUnderItsItem() async throws {
        let item = WatchmanItem(id: 30, workbenchID: 1, sessionID: 62, kind: "ask", question: "Use EUR?",
                                choice: "yes", unsure: true, createdAt: Self.date("2026-12-10T09:30:00Z"))
        let journal = WatchmanJournalViewModel(
            read: { .init(nights: [WatchmanNight(date: Self.date("2026-12-10T00:00:00Z"), decided: [item])], deciding: []) },
            now: { Self.date("2026-12-10T12:00:00Z") }, calendar: Self.calendar, actions: .none)
        let vm = try model(world([]), journal: journal)
        await vm.reload()
        await vm.undoItem(30)
        let error = try XCTUnwrap(vm.itemError(30), "a failed Undo is said under the item")
        XCTAssertTrue(error.contains("read-only"), error)
        XCTAssertNil(vm.itemError(31), "only under the item it was pressed on")
    }

    /// A press's line stays through rereads for anything else (the daemon
    /// commits every few seconds) and goes when the item itself changes.
    func testItemLineStaysUntilTheItemChanges() async throws {
        let item = WatchmanItem(id: 30, workbenchID: 1, sessionID: 62, kind: "ask", question: "Use EUR?",
                                choice: "yes", unsure: true, createdAt: Self.date("2026-12-10T09:30:00Z"))
        let journal = WatchmanJournalViewModel(
            read: { .init(nights: [WatchmanNight(date: Self.date("2026-12-10T00:00:00Z"), decided: [item])], deciding: []) },
            now: { Self.date("2026-12-10T12:00:00Z") }, calendar: Self.calendar, actions: .none)
        func row(outcome: String) -> OrchestratorFeedEntry {
            entry("watchman-62-2026-12-10", .watchman, at: "2026-12-10T09:30:00Z") {
                $0.watchman = OrchestratorWatchmanEntry(
                    sessionID: 62, targetID: 0, sessionTitle: "Build billing", day: "2026-12-10",
                    items: [OrchestratorWatchmanItem(id: 30, source: "item", at: "2026-12-10T09:30:00Z", kind: "ask",
                                                     state: "done", outcome: outcome, question: "Use EUR?",
                                                     choice: "yes", rationale: "", parkReason: "", unsure: false, feedback: "", decision: "",
                                                     why: "")])
            }
        }
        let world = world([row(outcome: "answered")])
        let vm = try model(world, journal: journal)
        await vm.reload()
        await vm.undoItem(30)
        XCTAssertNotNil(vm.itemError(30), "said under the item")
        world.snapshot.entries.append(message(5, at: "2026-12-10T11:50:00Z"))
        await vm.reload()
        await vm.reload()
        XCTAssertNotNil(vm.itemError(30), "a reread for something else keeps it")

        world.snapshot.entries[0] = row(outcome: "overridden")
        await vm.reload()
        XCTAssertNil(vm.itemError(30), "the item changed: the line goes")
    }

    /// Overlapping OKs: A's write fails after B's went through — A's line
    /// is said under A, never under B.
    func testOverlappingOKsKeepTheirOwnLines() async throws {
        struct Refused: LocalizedError { var errorDescription: String? { "the disk is full" } }
        let gate = HeldGate()
        let items = [30, 31].map {
            WatchmanItem(id: $0, workbenchID: 1, sessionID: 62, kind: "ask", question: "Use EUR?",
                         choice: "yes", unsure: true, createdAt: Self.date("2026-12-10T09:30:00Z"))
        }
        var actions = WatchmanJournalViewModel.Actions.none
        actions.write = { change in
            guard change == .ok(30) else { return true }
            await gate.pass()
            throw Refused()
        }
        let journal = WatchmanJournalViewModel(
            read: { .init(nights: [WatchmanNight(date: Self.date("2026-12-10T00:00:00Z"), decided: items)], deciding: []) },
            now: { Self.date("2026-12-10T12:00:00Z") }, calendar: Self.calendar, actions: actions)
        let vm = try model(world([]), journal: journal)
        await vm.reload()
        await journal.load()
        let first = Task { await vm.ok(30) }
        let held = await settles { gate.isHolding }
        await vm.ok(31)
        gate.release()
        await first.value
        XCTAssertTrue(held, "A's write was held while B's went")
        XCTAssertNil(vm.itemError(31), "B saved: nothing under B")
        let error = try XCTUnwrap(vm.itemError(30), "A's failure is said under A")
        XCTAssertTrue(error.contains("the disk is full"), error)
    }

    func testDaysFoldedExceptToday() async throws {
        // Yesterday: 11 actions, 2 twin items in one session group, one merge card, 3 messages.
        var yesterday = (0..<11).map { action(Int64(200 + $0), at: "2026-12-09T09:00:\(String(format: "%02d", $0))Z") }
        yesterday.append(watchman(items: 2, at: "2026-12-09T10:00:00Z"))
        yesterday.append(merge(52, at: "2026-12-09T11:00:00Z"))
        yesterday += (0..<3).map { message(Int64(300 + $0), at: "2026-12-09T12:00:0\($0)Z") }
        // An open Confirm card of the day before stays visible though its day is folded.
        let held = action(400, at: "2026-12-08T09:00:00Z", tool: "stop_session", status: "pending")
        let world = world(yesterday + [held, message(10, at: "2026-12-10T23:59:00Z")],
                          now: "2026-12-10T23:59:00Z")
        let vm = try model(world)
        await vm.reload()

        let days = vm.days
        XCTAssertEqual(days.dropFirst().map(\.title), ["Yesterday", "Today"])
        XCTAssertEqual(days.map(\.isExpanded), [false, false, true])
        XCTAssertEqual(days[1].foldedLine, "Yesterday · 14 events, 3 messages")
        XCTAssertEqual(days[0].pinned.map(\.id), ["action-400"])
        XCTAssertEqual(days[1].pinned, [])

        // Midnight: today becomes Yesterday and folds.
        while world.waits.isEmpty { await Task.yield() }
        XCTAssertEqual(world.waits.last, .seconds(60))
        world.now = Self.date("2026-12-11T00:00:00Z")
        vm.clockDidChange()
        XCTAssertEqual(vm.days.last?.title, "Yesterday")
        XCTAssertEqual(vm.days.last?.isExpanded, false)

        // The owner opens a folded day.
        vm.toggleDay(vm.days[1].id)
        XCTAssertEqual(vm.days[1].isExpanded, true)
        vm.stop()
    }

    func testRefusalOpensCardOrSetup() async throws {
        let toCard = action(26, tool: "hand_over", status: "failed",
                            result: "{\"line\":\"Say who merges first.\",\"refused\":\"merge_unset\",\"open\":\"setup_card\"}",
                            error: "merge_unset")
        let toSetup = action(27, tool: "edit_setup", status: "failed",
                             result: "{\"line\":\"Change it in Project setup.\",\"refused\":\"policy\",\"open\":\"project_setup\"}",
                             error: "policy")
        let world = world([toCard, toSetup])
        let vm = try model(world)
        await vm.reload()
        let line = vm.line(try XCTUnwrap(toCard.action))
        XCTAssertEqual(line.mark, .refused)
        XCTAssertEqual(line.opens, "setup_card")

        vm.openRefusal(try XCTUnwrap(toCard.action))
        XCTAssertTrue(vm.showsSetupCard)
        XCTAssertEqual(vm.setupCardFocus, 1)
        vm.openRefusal(try XCTUnwrap(toSetup.action))
        XCTAssertEqual(world.setupOpened, 1)
    }
}

/// The journal's feedback writes, as they went out.
private actor WriteLog {
    private(set) var all: [WatchmanFeedbackWrite] = []
    func add(_ write: WatchmanFeedbackWrite) { all.append(write) }
}
