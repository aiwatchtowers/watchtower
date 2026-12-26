import GRDB
import SwiftUI
import ViewInspector
import WatchtowerCore
import WatchtowerTestSupport
import XCTest
@testable import WatchtowerDesktop

/// The block card in the board's side panel (#1397): what `watchman block show` says of the open target, whoever has
/// its session.
@MainActor
final class WorkbenchTargetHoldTests: XCTestCase {
    private typealias Problem = WatchmanCenter.EditProblem

    private let step = WatchmanBlock(row: 4, key: "k1", lines: ["Sign in to the test account."], buttons: [.done, .cant])
    /// One row of `watchman block show --json`: the block as the progress has it.
    private static let reply = #"""
        {"blocks":[{"target":6,"block":{"row":4,"key":"k1","needs_owner":true,"lines":["Sign in to the test account."],
        "buttons":["done","cant"]}}]}
        """#

    /// Answers in order, the last one again and again; a gated answer waits.
    private final class Reads {
        var answers: [Result<WatchmanBlock?, Problem>]
        var gates: [Int: AsyncGate] = [:]
        var held = true
        private(set) var asked: [Int64] = []

        init(_ answers: Result<WatchmanBlock?, Problem>...) { self.answers = answers }

        func deps(tick: @escaping () async -> Void = {}) -> WorkbenchTargetHold.Deps {
            .init(mayBeBlocked: { _ in self.held }, read: { target in
                let index = self.asked.count
                self.asked.append(target)
                await self.gates[index]?.wait()
                return self.answers[min(index, self.answers.count - 1)]
            }, tick: tick)
        }
    }

    // MARK: - The CLI

    func testReadsGosBlock() async throws {
        let runner = FakeCLIRunner(stdout: Data(Self.reply.utf8))
        let block = try await WatchmanCenter(runner: runner).taskBlock(6).get()
        XCTAssertEqual(block, step)
        XCTAssertEqual(runner.invocations, [["watchman", "block", "show", "6", "--json"]])
        let gone = try await WatchmanCenter(runner: FakeCLIRunner(stdout: Data(#"{"blocks":[]}"#.utf8))).taskBlock(6).get()
        XCTAssertNil(gone, "a task that is not blocked is left out")
        let other = try await WatchmanCenter(runner: runner).taskBlock(7).get()
        XCTAssertNil(other, "another task's block answers nothing about this one")
    }

    /// "There, and does not read" is neither "not blocked" nor the agent's silence.
    func testABlockThatDoesNotReadIsSaid() async throws {
        let garbled = FakeCLIRunner(stdout: Data(#"{"blocks":[{"target":6,"block":{"row":"four"}}]}"#.utf8))
        let block = try await WatchmanCenter(runner: garbled).taskBlock(6).get()
        XCTAssertEqual(block, .unread)
        for reply in ["", "not json", #"{"error":"the database is busy"}"#] {
            let read = await WatchmanCenter(runner: FakeCLIRunner(stdout: Data(reply.utf8))).taskBlock(6)
            XCTAssertThrowsError(try read.get(), reply)
        }
    }

    // MARK: - Which tasks are asked about

    /// A blocked one, and one whose board has no Blocked column; no process starts for the others.
    func testOnlyATaskThatMayBeBlockedIsAsked() throws {
        let queue = try TestDatabase.create()
        try queue.write { db in
            let project = try TestDatabase.insertWorkbench(db)
            let ids = try ["blocked", "in_progress", "in_progress", "done"].map {
                try TestDatabase.insertWorkbenchTarget(db, projectID: project, status: $0)
            }
            try db.execute(sql: "UPDATE targets SET blocked_who = 'owner' WHERE id IN (?, ?)", arguments: [ids[2], ids[3]])
            XCTAssertEqual(try ids.map { try WorkbenchQueries.mayBeBlocked(db, target: $0) }, [true, false, true, false])
            XCTAssertFalse(try WorkbenchQueries.mayBeBlocked(db, target: 999))
        }
    }

    // MARK: - While the panel is open

    /// It changes without a write to the target, so it is read again; a task that is not blocked costs no process.
    func testReadsAgainWhileThePanelIsOpen() async {
        let hold = WorkbenchTargetHold()
        let reads = Reads(.success(nil), .success(step), .failure(Problem(line: "busy")))
        reads.held = false
        var seen: [WorkbenchTargetHold.Shown] = []
        var ticks = 0
        let watching = Task {
            await hold.watch(6, reads.deps {
                seen.append(hold.shown(6))
                ticks += 1
                if ticks == 1 { reads.held = true }
                if ticks == 4 { withUnsafeCurrentTask { $0?.cancel() } }
            })
        }
        await watching.value
        XCTAssertEqual(seen, [.nothing, .nothing, .block(step), .block(step)], "a failed read keeps the question on screen")
        XCTAssertEqual(reads.asked, [6, 6, 6])
    }

    /// The note is no dead end: the next look asks again by itself.
    func testAnUnreadBlockIsReadAgainByItself() async {
        let hold = WorkbenchTargetHold()
        let reads = Reads(.failure(Problem(line: "busy")), .success(.unread), .success(step))
        var seen: [WorkbenchTargetHold.Shown] = []
        await Task {
            await hold.watch(6, reads.deps {
                seen.append(hold.shown(6))
                if seen.count == 3 { withUnsafeCurrentTask { $0?.cancel() } }
            })
        }.value
        XCTAssertEqual(seen, [.unreadable, .block(.unread), .block(step)])
    }

    /// From the database's yes to Go's answer the card's place is kept, and Work on It is not the main button; a task
    /// Go does not hold is not shown as loading at every later look.
    func testTheCardsPlaceIsKeptWhileItIsRead() async throws {
        let hold = WorkbenchTargetHold()
        let reads = Reads(.success(step), .success(nil), .success(nil))
        let gates = [AsyncGate(), AsyncGate(), AsyncGate()]
        reads.gates = [0: gates[0], 2: gates[2]]
        func untilAsked(_ count: Int) async { for _ in 0..<1000 where reads.asked.count < count { await Task.yield() } }
        let first = Task { await hold.watch(6, reads.deps { withUnsafeCurrentTask { $0?.cancel() } }) }
        await untilAsked(1)
        XCTAssertEqual(hold.shown(6), .loading)
        XCTAssertTrue(hold.shown(6).hasMainButton)
        let view = try WorkbenchTargetHoldView(shown: .loading, target: 6, desk: WatchmanBlockDesk { _ in .settled }, links: .init())
        XCTAssertNoThrow(try view.inspect().find(WatchmanBlockCard.self), "as high as the card that comes")
        gates[0].release()
        await first.value
        XCTAssertEqual(hold.shown(6), .block(step))
        await hold.refresh(6, reads.deps())
        XCTAssertEqual(hold.shown(6), .nothing)
        let again = Task { await hold.refresh(6, reads.deps()) }
        await untilAsked(3)
        XCTAssertEqual(hold.shown(6), .nothing, "it was asked before")
        gates[2].release()
        _ = await again.value
    }

    func testANewTargetStartsEmpty() async {
        let hold = WorkbenchTargetHold()
        let reads = Reads(.success(step), .failure(Problem(line: "busy")))
        let once: () async -> Void = { withUnsafeCurrentTask { $0?.cancel() } }
        await Task { await hold.watch(6, reads.deps(tick: once)) }.value
        XCTAssertEqual(hold.shown(6), .block(step))
        XCTAssertEqual(hold.shown(7), .nothing, "never under another title")
        await Task { await hold.watch(7, reads.deps(tick: once)) }.value
        XCTAssertEqual(hold.shown(7), .unreadable)
    }

    /// The read after a press began later, so it wins over the poll's that ends after it.
    func testALateReadDoesNotBringTheOldQuestionBack() async {
        let hold = WorkbenchTargetHold()
        let reads = Reads(.success(step), .success(step), .success(nil))
        await Task { await hold.watch(6, reads.deps { withUnsafeCurrentTask { $0?.cancel() } }) }.value
        let gate = AsyncGate()
        reads.gates[1] = gate
        let slow = Task { await hold.refresh(6, reads.deps()) }
        for _ in 0..<1000 where reads.asked.count < 2 { await Task.yield() }
        let line = await hold.refresh(6, reads.deps())
        XCTAssertNil(line)
        gate.release()
        _ = await slow.value
        XCTAssertEqual(hold.shown(6), .nothing)
    }

    /// A read that fails after a press is the card's to say: only the read is tried again.
    func testAFailedReadAfterAPressIsReturned() async {
        let hold = WorkbenchTargetHold()
        let reads = Reads(.success(step), .failure(Problem(line: "busy")))
        await Task { await hold.watch(6, reads.deps { withUnsafeCurrentTask { $0?.cancel() } }) }.value
        let line = await hold.refresh(6, reads.deps())
        XCTAssertEqual(line, "busy")
    }

    // MARK: - The view

    /// The block is over and its agent did not start: the reason stands there, and Work on It is the main button again.
    func testAFailedStartGivesTheMainButtonBackToWorkOnIt() async throws {
        let ended = WatchmanBlock(row: 5, key: "k5", lines: ["#7 is finished. Go on?"], buttons: [.startAgain], startVerb: "go-on")
        let hold = WorkbenchTargetHold()
        let reads = Reads(.success(ended), .success(nil))
        await Task { await hold.watch(6, reads.deps { withUnsafeCurrentTask { $0?.cancel() } }) }.value
        XCTAssertTrue(hold.shown(6).hasMainButton)
        let desk = WatchmanBlockDesk { _ in .done(told: false) }
        await desk.press(.startAgain, on: .init(block: ended, target: 6), reread: { await hold.refresh(6, reads.deps()) },
                         start: { "claude is not installed" })
        XCTAssertFalse(hold.shown(6).hasMainButton)
        let view = try WorkbenchTargetHoldView(shown: hold.shown(6), target: 6, desk: desk, links: .init()).inspect()
        XCTAssertNoThrow(try view.find(text: "Could not do it: claude is not installed"))
        XCTAssertThrowsError(try view.find(button: "Start the agent again"), "Work on It is right above")
    }

    func testShowsTheCardTheNoteAndTheNotice() async throws {
        let desk = WatchmanBlockDesk { _ in .done(told: false) }
        func view(_ shown: WorkbenchTargetHold.Shown) -> WorkbenchTargetHoldView {
            WorkbenchTargetHoldView(shown: shown, target: 6, desk: desk, links: .init())
        }
        let card = try view(.block(step)).inspect()
        XCTAssertNoThrow(try card.find(text: "Sign in to the test account."))
        XCTAssertNoThrow(try card.find(button: "Done"))
        let unread = try view(.unreadable).inspect()
        XCTAssertNoThrow(try unread.find(text: "Could not read what this task waits for."))
        XCTAssertThrowsError(try unread.find(ViewType.Button.self), "a quiet note")
        XCTAssertThrowsError(try view(.nothing).inspect().find(ViewType.Text.self))

        // The panel's own desk: how the press ended stands here too.
        await desk.press(.done, on: .init(block: step, target: 6)) { nil }
        XCTAssertNoThrow(try view(.nothing).inspect().find(text: "Saved."))
    }

    /// One main button on screen: the card's, when it has one.
    func testWorkOnItGivesTheMainButtonToTheCard() {
        let waits = WatchmanBlock(row: 5, needsOwner: false, lines: ["Waits for #6."])
        XCTAssertTrue(WorkbenchTargetHold.Shown.block(step).hasMainButton)
        for shown in [.nothing, .unreadable, .block(waits)] as [WorkbenchTargetHold.Shown] { XCTAssertFalse(shown.hasMainButton) }
    }
}
