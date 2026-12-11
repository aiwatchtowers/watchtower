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
        var undos: [Int64] = []
        var undoResult = OrchestratorUndoResult(applied: true, text: "Handed #62 back to you.")
        var undoGate: CheckedContinuation<Void, Never>?
        var holdUndo = false
        var merged: [(Int64, Bool)] = []
        var mergedError: Error?
        var mergeSet = true
        var coachCalls: [(Int64, Bool)] = []
        var coachReason: String?
        var opened: [Int64] = []
        var liveSessions: Set<Int64> = []
        var setupOpened = 0
        var turnRunning = false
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
                await MainActor.run {
                    world.reads += 1
                    return world.snapshot
                }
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
            mergeIsSet: { [world] in world.mergeSet },
            coach: { [world] id, accept in
                world.coachCalls.append((id, accept))
                return world.coachReason
            },
            openSession: { [world] id in
                world.opened.append(id)
                return world.liveSessions.contains(id)
            },
            openProjectSetup: { [world] in world.setupOpened += 1 },
            turnRuns: { [world] _ in world.turnRunning },
            backgroundPaused: { [world] in world.paused }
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
                    OrchestratorWatchmanItem(id: Int64(100 + $0), source: "item", at: at, kind: "check",
                                             state: "done", outcome: "answered", question: "Use EUR?", choice: "yes",
                                             rationale: "", parkReason: "", decision: "", why: "")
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
        let item = WatchmanItem(id: 30, workbenchID: 1, sessionID: 62, kind: "check", question: "Use EUR?",
                                choice: "yes", unsure: true, createdAt: Self.date("2026-12-10T09:30:00Z"))
        let journal = WatchmanJournalViewModel(
            read: { .init(nights: [WatchmanNight(date: Self.date("2026-12-10T00:00:00Z"), decided: [item])], deciding: []) },
            now: { Self.date("2026-12-10T12:00:00Z") }, calendar: Self.calendar, actions: actions)
        let vm = try model(world([]), journal: journal)
        XCTAssertEqual(journal.scope, 1, "the console's journal shows its own workbench")
        await journal.load()
        XCTAssertEqual(journal.judgement(30)?.canJudge, true)

        await vm.ok(30)
        let written = await writes.all
        XCTAssertEqual(written, [.ok(30)])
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

    func testMergedRefusedChangedDropsCard() async throws {
        let world = world([merge(), merge(51)])
        world.mergedError = TowerWriteError("The item changed.", code: .changed)
        let vm = try model(world)
        await vm.reload()
        await vm.merged(try XCTUnwrap(world.snapshot.entries.first?.merge), anyway: false)
        let shown = vm.days.flatMap(\.entries).map(\.id)
        XCTAssertEqual(shown, ["merge-51"], "the changed card goes; the other stays")
        XCTAssertNil(vm.mergeErrors[50])

        // Any other failure keeps the card with the reason.
        world.mergedError = TowerWriteError("The daemon is not running.")
        await vm.merged(try XCTUnwrap(world.snapshot.entries.last?.merge), anyway: false)
        XCTAssertEqual(vm.mergeErrors[51], "The daemon is not running.")
        XCTAssertEqual(vm.days.flatMap(\.entries).map(\.id), ["merge-51"])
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

    func testClearedActionsFolded() async throws {
        let vm = try model(world([action(20, cleared: true), action(21), message(10)]))
        await vm.reload()
        let today = try XCTUnwrap(vm.days.last)
        XCTAssertEqual(today.cleared.map(\.id), ["action-20"])
        XCTAssertEqual(today.entries.map(\.id), ["action-21", "message-10"])
        XCTAssertEqual(OrchestratorFeedViewModel.clearedTitle, "Earlier actions (chat cleared)")
    }

    // MARK: - Now and failures

    func testNowPausedAndError() async throws {
        let world = world([])
        world.snapshot.now = OrchestratorNowRow(body: "Billing is in review.", trigger: "a session finished",
                                                builtAt: Self.date("2026-12-10T11:40:00Z"), error: "quota")
        world.paused = true
        let vm = try model(world)
        await vm.reload()
        let card = try XCTUnwrap(vm.nowCard)
        XCTAssertEqual(card.meta, "11:40, a session finished")
        XCTAssertEqual(card.banner, "Summary from 11:40 — could not refresh (quota). The feed below is live.")
        XCTAssertTrue(card.paused)
        XCTAssertEqual(card.body, "Billing is in review.")
    }

    func testInterruptedHasNoTryAgain() async throws {
        let cut = action(23, tool: "stop_session", status: "failed", error: OrchestratorFeedQueries.interruptedReason,
                         interrupted: "The Mac quit during the call.")
        let vm = try model(world([cut]))
        await vm.reload()
        let line = vm.line(try XCTUnwrap(cut.action))
        XCTAssertEqual(line.mark, .failed)
        XCTAssertEqual(line.text, "Interrupted — result unknown…")
        XCTAssertEqual(line.detail, "The Mac quit during the call.")
        XCTAssertFalse(line.offersTryAgain)
    }

    // MARK: - Coach, sessions, setup edits

    func testCoachAcceptAndDecline() async throws {
        let world = world([coach(60), coach(61)])
        let vm = try model(world)
        await vm.reload()
        await vm.decideCoach(try XCTUnwrap(world.snapshot.entries[0].coach), accept: true)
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
        vm.openSession(62)
        XCTAssertNil(vm.notice)
        vm.openSession(63)
        XCTAssertEqual(vm.notice, "Session #63 was deleted.")
        XCTAssertEqual(world.opened, [62, 63])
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
