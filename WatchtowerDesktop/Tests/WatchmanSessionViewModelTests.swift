import ChatUI
import ChatWire
import DesignKit
import Foundation
import GRDB
import ViewInspector
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport
import os
import XCTest

/// The session's Watchman view model (spec 2026-12-09-watchman-mode §4): what the side panel lists, where its rows
/// lead, Progress and back, OK on a decision line, the judging banners, the goal-reached report, and each read or
/// write that fails or changes under an open drill-in.
@MainActor
final class WatchmanSessionViewModelTests: XCTestCase {
    private struct Boom: Error {}

    /// The reads the model makes, answered in order; the last answer repeats.
    private final class Reads: @unchecked Sendable {
        private let lock = NSLock()
        private var answers: [Result<WatchmanSessionSnapshot?, Error>]
        private(set) var count = 0

        init(_ answers: [Result<WatchmanSessionSnapshot?, Error>]) { self.answers = answers }

        func next() throws -> WatchmanSessionSnapshot? {
            lock.lock()
            defer { lock.unlock() }
            count += 1
            let answer = answers.count > 1 ? answers.removeFirst() : answers[0]
            return try answer.get()
        }

        func set(_ answer: Result<WatchmanSessionSnapshot?, Error>) {
            lock.lock()
            answers = [answer]
            lock.unlock()
        }
    }

    private final class Recorder {
        var progressReads = 0
        var progressTargets: [Int64] = []
        var progress: [Result<WatchmanProgress, WatchmanCenter.EditProblem>] = []
        var oks: [Int64] = []
        var okLine: String?
        /// Runs while an OK is being saved.
        var duringOK: (() async -> Void)?
        var corrected: [Int64] = []
        /// Runs once inside the next Progress read, before it answers.
        var during: (() async -> Void)?
    }

    private let now = Date(timeIntervalSince1970: 1_796_895_600) // 2026-12-10T09:40:00Z
    private var utc: Calendar {
        var calendar = Calendar(identifier: .gregorian)
        calendar.timeZone = TimeZone(identifier: "UTC") ?? .gmt
        return calendar
    }

    // MARK: - Fixtures

    private func panel(
        criteria: [WatchmanGoalPanel.Criterion]? = nil,
        reachedAt: Date? = nil,
        judgeFailures: Int = 0
    ) -> WatchmanGoalPanel {
        WatchmanGoalPanel(
            session: 42, workbenchID: 1, targetID: 4, goal: "Ship the cache layer", revision: 2,
            criteria: criteria ?? [
                .init(id: 1, text: "Hit rate over 80%", verdict: .met, why: "Measured 86%",
                      evidence: [.init(kind: "test", ref: "TestHitRate", label: "TestHitRate")]),
                .init(id: 2, text: "No stale reads", verdict: .notMet, why: "One stale read in the soak"),
                .init(id: 3, text: "Docs updated")
            ],
            reachedAt: reachedAt, judgeFailures: judgeFailures, autoMerge: "off"
        )
    }

    private func item(_ id: Int64, outcome: String = "answered", feedback: String = "") -> WatchmanItem {
        WatchmanItem(id: id, sessionID: 42, targetID: 4, outcome: outcome, question: "Per workbench or global?",
                     choice: "Per workbench", rationale: "You split settings per workbench.", confidence: "low",
                     createdAt: now, decidedAt: now, feedback: feedback)
    }

    private func snapshot(_ panel: WatchmanGoalPanel? = nil, items: [WatchmanItem]? = nil) -> WatchmanSessionSnapshot {
        let items = items ?? [item(7), item(8, outcome: "parked")]
        return WatchmanSessionSnapshot(panel: panel ?? self.panel(),
                                       decisions: WatchmanDecisions(items: items, total: items.count, new: 1),
                                       waiting: [item(9, outcome: "parked")])
    }

    private func progress(now line: String = "running tests", target: Int64 = 4) throws -> WatchmanProgress {
        let json = Data("""
            {"target_id":\(target),"met":1,"total":3,"merged":1,"tasks":2,"running":1,"rounds_today":2,"decisions":2,
            "corrections":0,"items":[{"target_id":5,"title":"Store","stage":"merged","blocked":false,"now":"",
            "since_change_ns":0,"session_id":0,"rounds":null},{"target_id":6,"title":"Evict","stage":"code",
            "blocked":false,"now":"\(line)","since_change_ns":60000000000,"session_id":42,"rounds":null}],
            "timeline":[{"at":"2026-12-10T08:00:00Z","kind":"criterion","text":"Hit rate: met","ref":"criterion:1"}]}
            """.utf8)
        return try JSONDecoder().decode(WatchmanProgress.self, from: json)
    }

    // MARK: - A notice's task (#1397)

    /// The task may be newer than the Progress on screen: its detail opens once a fresh one has it.
    func testANoticeOpensItsTaskOnceItIsRead() async throws {
        let recorder = Recorder()
        recorder.progress = [.success(try progress(target: 4))]
        let model = model(Reads([.success(snapshot())]), recorder)
        await model.load()
        let opened = await model.reveal(task: 6)
        XCTAssertTrue(opened)
        XCTAssertEqual(model.route, .task(6))
        model.back()
        let gone = await model.reveal(task: 99)
        XCTAssertFalse(gone, "a task the goal no longer has is the Board's")
        XCTAssertEqual(model.route, .status)
    }

    /// The old Progress has the task, not what holds it: a detail with no question is no answer to the notice.
    func testANoticeWhoseTaskCannotBeReadIsTheBoards() async throws {
        let recorder = Recorder()
        recorder.progress = [.success(try progress(target: 4)), .failure(.init(line: "busy"))]
        let model = model(Reads([.success(snapshot())]), recorder)
        await model.load()
        await model.readProgress()
        let opened = await model.reveal(task: 6)
        XCTAssertFalse(opened)
    }

    /// The owner went on while it was read: his row stands.
    func testANoticeDoesNotTakeTheOwnersRowAway() async throws {
        let recorder = Recorder()
        recorder.progress = [.success(try progress(target: 4))]
        let model = model(Reads([.success(snapshot())]), recorder)
        await model.load()
        recorder.during = { _ = model.open(.criterion(1)) }
        let settled = await model.reveal(task: 6)
        XCTAssertTrue(settled, "the Board does not take his row away either")
        XCTAssertEqual(model.route, .criterion(1))
    }

    // MARK: - The goal's view goes to another session

    /// The view that left is cancelled in the middle of its Progress read: what that read answers is no error line of
    /// the goal, and the view that came reads Progress itself once that read is over.
    func testAProgressReadOfTheViewThatLeftIsDropped() async throws {
        let recorder = Recorder()
        recorder.progress = [.failure(.init(line: "cancelled")), .success(try progress())]
        let model = model(Reads([.success(snapshot())]), recorder)
        let gate = HeldGate()
        var between: String?
        recorder.during = {
            await gate.pass()
            recorder.during = { between = model.progressError }
        }
        let old = Task { await model.watch() }
        await untilObserved { model.progressLoading }
        let reads = Reads([.success(snapshot())])
        model.move(to: 43, deps: deps(reads, recorder))
        old.cancel()
        let new = Task { await model.watch() }
        while reads.count < 1 { await Task.yield() }
        for _ in 0..<100 { await Task.yield() } // the view that came is at its own Progress read by now
        gate.release()
        await old.value
        await new.value
        XCTAssertEqual(model.sessionID, 43)
        XCTAssertEqual(recorder.progressReads, 2)
        XCTAssertNil(between)
        XCTAssertNil(model.progressError)
        XCTAssertEqual(model.tasks.map(\.targetID), [5, 6])
    }

    /// A read of the session before the move comes back after it: the goal on screen is not taken away.
    func testAReadOfTheSessionBeforeTheMoveIsDropped() async throws {
        let gate = HeldGate()
        let recorder = Recorder()
        let reads = Reads([.success(snapshot()), .success(nil)])
        var slow = deps(reads, recorder)
        slow.read = { _ in
            let read = try reads.next()
            if read == nil { await gate.pass() }
            return read
        }
        let model = WatchmanSessionViewModel(sessionID: 42, deps: slow)
        await model.load()
        let reading = Task { await model.load() }
        while !gate.isHolding { await Task.yield() }
        model.move(to: 43, deps: deps(Reads([.success(snapshot())]), recorder))
        gate.release()
        await reading.value
        XCTAssertEqual(model.phase, .ready)
        XCTAssertEqual(model.sessionID, 43)
    }

    /// Stands for the chat a view has open; the model holds it weakly.
    private let chat = NSObject()

    private func model(
        _ reads: Reads,
        _ recorder: Recorder,
        tick: @escaping @Sendable (Duration) async throws -> Void = { _ in throw CancellationError() }
    ) -> WatchmanSessionViewModel {
        WatchmanSessionViewModel(sessionID: 42, deps: deps(reads, recorder, tick: tick))
    }

    private func deps(
        _ reads: Reads,
        _ recorder: Recorder,
        tick: @escaping @Sendable (Duration) async throws -> Void = { _ in throw CancellationError() }
    ) -> WatchmanSessionViewModel.Deps {
        .init(
            read: { _ in try reads.next() },
            progress: { _, _, target in
                recorder.progressReads += 1
                recorder.progressTargets.append(target)
                if let during = recorder.during {
                    recorder.during = nil
                    await during()
                }
                return recorder.progress.count > 1 ? recorder.progress.removeFirst()
                    : recorder.progress.first ?? .failure(.init(line: "no fake answer"))
            },
            ok: { item in
                recorder.oks.append(item.id)
                await recorder.duringOK?()
                return recorder.okLine
            },
            correct: { recorder.corrected.append($0.id) },
            tick: tick,
            now: { [now] in now },
            calendar: utc
        )
    }

    private func ready(_ snapshot: WatchmanSessionSnapshot? = nil,
                       progress: Result<WatchmanProgress, WatchmanCenter.EditProblem>? = nil)
        async throws -> (WatchmanSessionViewModel, Reads, Recorder) {
        let reads = Reads([.success(snapshot ?? self.snapshot())])
        let recorder = Recorder()
        recorder.progress = [try progress ?? .success(self.progress())]
        let model = model(reads, recorder)
        await model.watch()
        XCTAssertEqual(model.phase, .ready)
        return (model, reads, recorder)
    }

    // MARK: - The panel

    /// "New goal…" opens the arm sheet, which a session Watchman takes none of cannot have: no button for it.
    func testTheReachedCardShowsNewGoalOnlyWhenItCanBeOpened() async throws {
        let (model, _, _) = try await ready(snapshot(panel(reachedAt: now)))
        let report = WatchmanReachedReport(note: "", handedAt: nil, reachedAt: now, state: .unarmed)
        for newGoal in [nil, {}] as [(() -> Void)?] {
            let card = WatchmanReachedCard(model: model, actions: WatchmanSessionActions(newGoal: newGoal), at: now, report: report)
            let inspected = try card.inspect()
            XCTAssertEqual((try? inspected.find(button: WatchmanSessionCopy.newGoal)) != nil, newGoal != nil)
            XCTAssertNoThrow(try inspected.find(button: WatchmanSessionCopy.finish))
            XCTAssertNoThrow(try inspected.find(button: WatchmanSessionCopy.progress))
        }
    }

    /// A decision you said in the chat opens in the panel, by its own ids: Watchman's 7 is another one.
    func testYourDecisionOpensItsDetail() async throws {
        let mine = SessionDecision(id: 9, workbenchID: 1, sessionID: nil, targetID: 4, askID: nil, decidedBy: .owner,
                                   decision: "do all tasks", why: "", ifWrong: "", ownerQuote: "do them all",
                                   createdAt: "2026-12-10T12:31:00Z", sessionTitle: nil, targetTitle: nil)
        let read = snapshot()
        let (model, _, _) = try await ready(WatchmanSessionSnapshot(
            panel: read.panel, decisions: WatchmanDecisions(items: read.decisions.items, total: 3, new: 1, owner: [mine])
        ))
        model.open(.ownerDecision(7))
        XCTAssertEqual(model.route, .status, "no such decision of yours")
        model.open(.ownerDecision(9))
        XCTAssertEqual(model.route, .ownerDecision(9))
        let detail = try WatchmanOwnerDecisionDetail(model: model, decisionID: 9).inspect()
        for text in ["Decision · 12:31", "do all tasks", "do them all"] {
            XCTAssertNoThrow(try detail.find(text: text))
        }
        XCTAssertThrowsError(try detail.find(text: "Your words"), "a header the mockup does not have")
        model.back()
        XCTAssertEqual(model.route, .status)
    }

    func testPanelRowsFromGoal() async throws {
        let (model, _, recorder) = try await ready()
        XCTAssertEqual(model.panel?.goal, "Ship the cache layer")
        XCTAssertEqual(model.panel?.criteria.map(\.verdict), [.met, .notMet, .open])
        XCTAssertEqual(model.snapshot?.decisions.items.map(\.id), [7, 8])
        XCTAssertEqual(recorder.progressReads, 1, "the tasks come from Progress, read once on open")
        XCTAssertEqual(model.tasks.map(\.targetID), [5, 6])
        XCTAssertEqual(model.liveLine, WatchmanSessionCopy.liveLine("running tests"), "this session's task is live")
        XCTAssertEqual(model.leftForOwner.map(\.id), [9], "what waits for the owner is left for the owner")
    }

    /// A session working on the goal's target itself has no task: its live line comes from Progress's root
    /// fields, and the task totals stay without it.
    func testSessionOnTheGoalsOwnTargetHasALiveLine() async throws {
        let json = Data("""
            {"target_id":4,"met":0,"total":1,"merged":0,"tasks":1,"running":0,"rounds_today":0,"decisions":0,
            "corrections":0,"items":[{"target_id":5,"title":"Store","stage":"plan","blocked":false,"now":"",
            "since_change_ns":0,"session_id":0,"rounds":null}],"timeline":[],
            "root_session_id":42,"root_now":"writing the plan"}
            """.utf8)
        let progress = try JSONDecoder().decode(WatchmanProgress.self, from: json)
        let (model, _, _) = try await ready(progress: .success(progress))
        XCTAssertEqual(model.liveLine, WatchmanSessionCopy.liveLine("writing the plan"))
        XCTAssertEqual(model.tasks.map(\.targetID), [5], "the root is no task")
        let plan = WatchmanPanelPlan(tasks: model.tasks)
        XCTAssertEqual(WatchmanSessionCopy.tasksCount(merged: plan.merged.count, total: plan.total), "0 of 1 tasks")
    }

    // MARK: - Read from the database

    /// The model over a real database: the panel and one item by id as the app reads them.
    private func model(
        _ pool: DatabasePool,
        session: Int64,
        _ recorder: Recorder,
        hold: (@Sendable (Int64) async -> Void)? = nil
    ) -> WatchmanSessionViewModel {
        WatchmanSessionViewModel(sessionID: session, deps: .init(
            read: { session in try await pool.read { try WatchmanSessionSnapshot.read($0, session: session) } },
            progress: { _, _, target in
                recorder.progressReads += 1
                recorder.progressTargets.append(target)
                if let during = recorder.during {
                    recorder.during = nil
                    await during()
                }
                return recorder.progress.count > 1 ? recorder.progress.removeFirst()
                    : recorder.progress.first ?? .failure(.init(line: "no fake answer"))
            },
            ok: { _ in nil },
            correct: { _ in },
            item: { id in
                await hold?(id)
                return try await pool.read { try WatchmanJournalQueries.items($0, ids: [id]).first }
            },
            tick: { _ in throw CancellationError() },
            now: { [now] in now },
            calendar: utc
        ))
    }

    /// A session under an armed group shows the group's goal: Progress is read for that goal, not the session's
    /// own target; a read that answers after the view moved to another goal is dropped and the shown one read.
    func testProgressFollowsTheGoalOnScreen() async throws {
        let (pool, path) = try TestDatabase.createPool()
        defer { TestDatabase.cleanup(path: path) }
        let (group, task, session) = try await pool.write { db -> (Int64, Int64, Int64) in
            let project = try TestDatabase.insertWorkbench(db, folder: "/tmp/acme")
            let group = try TestDatabase.insertWorkbenchTarget(db, projectID: project)
            let task = try TestDatabase.insertWorkbenchTarget(db, projectID: project, parentID: group)
            try TestDatabase.insertWatchmanGoal(db, target: group, verdicts: ["open"])
            try TestDatabase.armWatchman(db, "target", group)
            let session = try TerminalSessionQueries.create(db, .init(
                projectID: project, kind: .claude, title: "one", folderPath: "/tmp/acme",
                agentSessionID: UUID().uuidString.lowercased())).id
            try TestDatabase.setSessionTarget(db, session: session, target: task)
            return (group, task, session)
        }
        let recorder = Recorder()
        recorder.progress = [.success(try progress(target: group)), .success(try progress(target: task))]
        let model = model(pool, session: session, recorder)
        // While the group's Progress runs, the task gets a goal of its own: the view moves to it.
        recorder.during = {
            try? await pool.write { try TestDatabase.insertWatchmanGoal($0, target: task, verdicts: ["open"]) }
            await model.load()
        }
        await model.watch()
        XCTAssertEqual(model.panel?.targetID, task)
        XCTAssertEqual(recorder.progressTargets, [group, task], "the shown goal's Progress, read again once it moved")
        XCTAssertEqual(model.progress?.targetID, task, "the group's late answer is not shown under the task's goal")
    }

    /// #2732 S5: a Progress read that answers after the goal on screen was edited (same target, a new revision) is
    /// dropped and the edited goal read again.
    func testProgressOfAnOlderGoalRevisionIsDropped() async throws {
        let (pool, path) = try TestDatabase.createPool()
        defer { TestDatabase.cleanup(path: path) }
        let (target, session) = try await pool.write { db -> (Int64, Int64) in
            let project = try TestDatabase.insertWorkbench(db, folder: "/tmp/acme")
            let target = try TestDatabase.insertWorkbenchTarget(db, projectID: project)
            try TestDatabase.insertWatchmanGoal(db, target: target, verdicts: ["open"])
            try TestDatabase.armWatchman(db, "target", target)
            let session = try TerminalSessionQueries.create(db, .init(
                projectID: project, kind: .claude, title: "one", folderPath: "/tmp/acme",
                agentSessionID: UUID().uuidString.lowercased())).id
            try TestDatabase.setSessionTarget(db, session: session, target: target)
            return (target, session)
        }
        let recorder = Recorder()
        recorder.progress = [.success(try progress(now: "old goal", target: target)),
                             .success(try progress(now: "edited goal", target: target))]
        let model = model(pool, session: session, recorder)
        recorder.during = {
            try? await pool.write {
                try $0.execute(sql: "UPDATE watchman_goals SET goal = 'Ship it faster', revision = revision + 1 WHERE target_id = ?",
                               arguments: [target])
            }
            await model.load()
        }
        await model.watch()
        XCTAssertEqual(model.panel?.revision, 2)
        XCTAssertEqual(recorder.progressTargets, [target, target], "read again for the edited goal")
        XCTAssertEqual(model.progress?.items.last?.now, "edited goal", "the older revision's answer is not shown")
    }

    /// A decision line older than the panel's capped list still opens: it is read by its id, and stays open
    /// across the next reread.
    func testDecisionOutsideTheListOpensByItsID() async throws {
        let (pool, path) = try TestDatabase.createPool()
        defer { TestDatabase.cleanup(path: path) }
        let (session, oldest) = try await pool.write { db -> (Int64, Int64) in
            let project = try TestDatabase.insertWorkbench(db, folder: "/tmp/acme")
            let goal = try TestDatabase.insertWorkbenchTarget(db, projectID: project)
            try TestDatabase.insertWatchmanGoal(db, target: goal, verdicts: ["open"])
            let session = try TerminalSessionQueries.create(db, .init(
                projectID: project, kind: .claude, title: "one", folderPath: "/tmp/acme",
                agentSessionID: UUID().uuidString.lowercased())).id
            try TestDatabase.setSessionTarget(db, session: session, target: goal)
            var ids: [Int64] = []
            for minute in 0...WatchmanJournalQueries.panelDecisions {
                try db.execute(sql: """
                    INSERT INTO watchman_items (workbench_id, target_id, session_id, kind, ref_kind, ref_id, state,
                        outcome, question, created_at, decided_at)
                    VALUES (?, ?, ?, 'ask', 'ask', ?, 'done', 'answered', ?, ?, ?)
                    """, arguments: [project, goal, session, minute + 1, "Q\(minute)",
                                     String(format: "2026-12-10T%02d:%02d:00Z", minute / 60, minute % 60),
                                     String(format: "2026-12-10T%02d:%02d:00Z", minute / 60, minute % 60)])
                ids.append(db.lastInsertedRowID)
            }
            return (session, ids[0])
        }
        let model = model(pool, session: session, Recorder())
        await model.watch()
        XCTAssertNil(model.snapshot?.decisions.items.first { $0.id == oldest }, "past the panel's cap")
        model.open(.decision(oldest))
        await untilObserved { model.route == .decision(oldest) }
        XCTAssertEqual(model.decision(oldest)?.question, "Q0")
        await model.load()
        XCTAssertEqual(model.route, .decision(oldest), "a reread keeps it open")
    }

    /// A session with more decisions than the panel lists; the two oldest are past the cap.
    private struct PastTheCap {
        let pool: DatabasePool
        let path: String
        let session: Int64
        let first: Int64
        let second: Int64
    }

    private func decisionsPastTheCap() async throws -> PastTheCap {
        let (pool, path) = try TestDatabase.createPool()
        let (session, ids) = try await pool.write { db -> (Int64, [Int64]) in
            let project = try TestDatabase.insertWorkbench(db, folder: "/tmp/acme")
            let goal = try TestDatabase.insertWorkbenchTarget(db, projectID: project)
            try TestDatabase.insertWatchmanGoal(db, target: goal, verdicts: ["open"])
            let session = try TerminalSessionQueries.create(db, .init(
                projectID: project, kind: .claude, title: "one", folderPath: "/tmp/acme",
                agentSessionID: UUID().uuidString.lowercased())).id
            try TestDatabase.setSessionTarget(db, session: session, target: goal)
            var ids: [Int64] = []
            for minute in 0...(WatchmanJournalQueries.panelDecisions + 1) {
                try db.execute(sql: """
                    INSERT INTO watchman_items (workbench_id, target_id, session_id, kind, ref_kind, ref_id, state,
                        outcome, question, created_at, decided_at)
                    VALUES (?, ?, ?, 'ask', 'ask', ?, 'done', 'answered', ?, ?, ?)
                    """, arguments: [project, goal, session, minute + 1, "Q\(minute)",
                                     String(format: "2026-12-10T%02d:%02d:00Z", minute / 60, minute % 60),
                                     String(format: "2026-12-10T%02d:%02d:00Z", minute / 60, minute % 60)])
                ids.append(db.lastInsertedRowID)
            }
            return (session, ids)
        }
        return PastTheCap(pool: pool, path: path, session: session, first: ids[0], second: ids[1])
    }

    /// Two older decisions opened one after the other: the first one's read comes back last and loses.
    func testLateDecisionReadLosesToTheNewerOpen() async throws {
        let fixture = try await decisionsPastTheCap()
        let (pool, session, first, second) = (fixture.pool, fixture.session, fixture.first, fixture.second)
        defer { TestDatabase.cleanup(path: fixture.path) }
        let (released, release) = AsyncStream<Void>.makeStream()
        let model = model(pool, session: session, Recorder()) { id in
            guard id == first else { return }
            for await _ in released { break }
        }
        await model.watch()
        XCTAssertNil(model.snapshot?.decisions.items.first { $0.id == first || $0.id == second }, "past the cap")
        let late = model.open(.decision(first))
        await model.open(.decision(second))?.value
        XCTAssertEqual(model.route, .decision(second))
        release.yield()
        await late?.value
        XCTAssertEqual(model.route, .decision(second), "the late read of the first one loses")
        XCTAssertEqual(model.decision(second)?.question, "Q1")
        XCTAssertNil(model.decision(first))
    }

    /// The periodic reread of the open decision A comes back after the owner opened B (read while the reread was
    /// out): B stands.
    func testLateRereadLosesToADecisionOpenedMeanwhile() async throws {
        let fixture = try await decisionsPastTheCap()
        let (pool, session, first, second) = (fixture.pool, fixture.session, fixture.first, fixture.second)
        defer { TestDatabase.cleanup(path: fixture.path) }
        let gate = RereadGate(first: first, second: second)
        let model = model(pool, session: session, Recorder()) { await gate.pass($0) }
        await model.watch()
        await model.open(.decision(first))?.value
        XCTAssertEqual(model.decision(first)?.question, "Q0")
        await gate.holdNext()
        let openSecond = model.open(.decision(second))
        let reload = Task { await model.load() }
        await gate.rereadStarted()
        await gate.releaseSecond()
        await openSecond?.value
        XCTAssertEqual(model.route, .decision(second))
        await gate.releaseFirst()
        await reload.value
        XCTAssertEqual(model.route, .decision(second))
        XCTAssertEqual(model.decision(second)?.question, "Q1", "the reread of the first one does not replace it")
    }

    func testGoalLessSessionKeepsThePlainLook() async {
        let model = model(Reads([.success(nil)]), Recorder())
        await model.watch()
        XCTAssertEqual(model.phase, .legacy)
        XCTAssertNil(model.progress, "no goal, no Progress read")
    }

    func testCriterionRowOpensDetail() async throws {
        let (model, _, _) = try await ready()
        model.open(.criterion(2))
        XCTAssertEqual(model.route, .criterion(2))
        XCTAssertEqual(model.criterion(2)?.why, "One stale read in the soak")
        model.back()
        XCTAssertEqual(model.route, .status)
        model.open(.criterion(99))
        XCTAssertEqual(model.route, .status, "a row that is not there opens nothing")
        model.open(.task(6))
        XCTAssertEqual(model.route, .task(6))
        model.open(.decision(7))
        XCTAssertEqual(model.route, .decision(7))
    }

    func testProgressRouteAndBack() async throws {
        let (model, _, recorder) = try await ready()
        model.openProgress()
        XCTAssertTrue(model.showsProgress)
        await model.readProgress()
        XCTAssertGreaterThanOrEqual(recorder.progressReads, 2, "opening Progress reads it afresh")
        XCTAssertEqual(model.progress?.timeline.first?.ref, .criterion(1))
        model.closeProgress()
        XCTAssertFalse(model.showsProgress)
        // The task bar is a way in (spec 2026-12-25, part 2); its count is Progress's own.
        let plan = WatchmanPanelPlan(tasks: model.tasks)
        XCTAssertEqual(plan.merged.count, model.progress?.merged)
        XCTAssertEqual(WatchmanSessionCopy.tasksCount(merged: plan.merged.count, total: plan.total), "1 of 2 tasks")
    }

    // MARK: - Failures under the view

    func testProgressReadFailureKeepsTheLastGood() async throws {
        let (model, _, recorder) = try await ready()
        recorder.progress = [.failure(.init(line: "watchman progress: workbench 1 not found"))]
        await model.readProgress()
        XCTAssertEqual(model.progressError, "watchman progress: workbench 1 not found")
        XCTAssertEqual(model.tasks.map(\.targetID), [5, 6], "the last good Progress stays")
        recorder.progress = [try .success(progress(now: ""))]
        await model.readProgress()
        XCTAssertNil(model.progressError, "a good read clears the error")
        XCTAssertNil(model.liveLine, "an empty Now shows nothing")
    }

    /// A read already under way may hold the state from before a press on a blocked task: another one follows it (#1397).
    func testRereadAfterAPressIsAFreshRead() async throws {
        let (model, _, recorder) = try await ready()
        let before = recorder.progressReads
        var reread: Task<String?, Never>?
        recorder.during = {
            reread = Task { await model.rereadProgress() }
            await Task.yield()
        }
        await model.readProgress()
        let line = try await XCTUnwrap(reread).value
        XCTAssertNil(line)
        XCTAssertEqual(recorder.progressReads, before + 2)
    }

    /// A held goal without tasks opens like a task, and its detail stays when it is held no more: it says how the
    /// press ended (#1397).
    func testHeldGoalOpensAsATask() async throws {
        let held = try JSONDecoder().decode(WatchmanProgress.self, from: Data("""
            {"target_id":4,"met":0,"total":3,"merged":0,"tasks":0,"running":0,"rounds_today":0,"decisions":0,
            "corrections":0,"items":[],"timeline":[],"block":{"row":4,"needs_owner":true,"lines":["Sign in."],
            "buttons":["done","cant"]}}
            """.utf8))
        let (model, _, recorder) = try await ready(progress: .success(held))
        XCTAssertEqual(model.heldGoal?.title, "Ship the cache layer")
        XCTAssertEqual(model.task(4)?.block?.lines, ["Sign in."])
        model.open(.task(4))
        recorder.progress = [try .success(progress())]
        await model.readProgress()
        XCTAssertNil(model.heldGoal)
        XCTAssertEqual(model.route, .task(4))
    }

    func testFirstProgressReadFailsShowsTheLine() async throws {
        let (model, _, _) = try await ready(progress: .failure(.init(line: "Couldn't read Progress")))
        XCTAssertNil(model.progress)
        XCTAssertEqual(model.progressError, "Couldn't read Progress")
        XCTAssertTrue(model.tasks.isEmpty)
    }

    func testFirstReadFailsThenALaterOneMarksStale() async throws {
        let reads = Reads([.failure(Boom())])
        let model = model(reads, Recorder())
        await model.load()
        XCTAssertEqual(model.phase, .failed(WatchmanSessionCopy.readFailed))
        reads.set(.success(snapshot()))
        await model.load()
        XCTAssertEqual(model.phase, .ready, "Retry reads again")
        reads.set(.failure(Boom()))
        await model.load()
        XCTAssertEqual(model.phase, .ready, "a later failure keeps what is shown")
        XCTAssertTrue(model.stale)
        reads.set(.success(snapshot()))
        await model.load()
        XCTAssertFalse(model.stale)
    }

    func testGoalEditedElsewhereClosesAGoneCriterion() async throws {
        let (model, reads, _) = try await ready()
        model.open(.criterion(2))
        reads.set(.success(snapshot(panel(criteria: [.init(id: 1, text: "Hit rate over 80%", verdict: .met)]))))
        await model.load()
        XCTAssertEqual(model.route, .status, "the criterion is gone from the edited goal")
        model.open(.criterion(1))
        reads.set(.success(snapshot(panel(criteria: [.init(id: 1, text: "Hit rate over 90%")]))))
        await model.load()
        XCTAssertEqual(model.route, .criterion(1), "a criterion still there stays open, with its new text")
        XCTAssertEqual(model.criterion(1)?.text, "Hit rate over 90%")
    }

    func testTakenBackElsewhereWhileADrillInIsOpen() async throws {
        let (model, reads, _) = try await ready()
        model.open(.decision(7))
        model.openProgress()
        reads.set(.success(nil))
        await model.load()
        XCTAssertEqual(model.phase, .legacy, "the goal is gone with the session")
        XCTAssertEqual(model.route, .status)
        XCTAssertFalse(model.showsProgress)
    }

    // MARK: - OK and Correct…

    func testDecisionLineOKWritesFeedback() async throws {
        let (model, reads, recorder) = try await ready()
        let before = reads.count
        await model.ok(item(7))
        XCTAssertEqual(recorder.oks, [7])
        XCTAssertNil(model.feedbackLines[7])
        XCTAssertEqual(reads.count, before + 1, "a stored OK reads the panel again")
        await model.ok(item(9, feedback: "ok"))
        XCTAssertEqual(recorder.oks, [7], "a decision already judged offers no OK")
        model.correct(item(10))
        XCTAssertEqual(recorder.corrected, [10])
    }

    /// The chat's line holds its own copy of the decision: it reads OK'd from the press, a second press on the stale
    /// copy writes nothing, and the chat is read again at once.
    func testOKShowsAtOnceAndIsPressedOnce() async throws {
        let (model, _, recorder) = try await ready()
        let stale = item(7)
        var follows = 0
        model.follow(chat, by: UUID()) { follows += 1 }
        recorder.duringOK = { [weak model] in
            // Once: a broken guard fails below instead of calling itself.
            recorder.duringOK = nil
            guard let model else { return XCTFail("the model is gone") }
            XCTAssertTrue(model.isOKd(stale), "shown while the save is under way")
            XCTAssertFalse(model.offersFeedback(stale))
            await model.ok(stale)
        }
        await model.ok(stale)
        XCTAssertTrue(model.isOKd(stale), "the copy not reread yet")
        XCTAssertFalse(model.offersFeedback(stale))
        XCTAssertEqual(follows, 1, "the chat rereads its decisions")
        await model.ok(stale)
        model.correct(stale)
        XCTAssertEqual(recorder.oks, [7])
        XCTAssertEqual(recorder.corrected, [])
    }

    /// Two windows on one session share the model: each view has its own follow, and one that goes takes only its own.
    func testEachViewFollowsItsOwnChat() async throws {
        let (model, reads, recorder) = try await ready()
        let (one, two) = (UUID(), UUID())
        let other = NSObject()
        var looked: [String] = []
        func looks() async -> [String] {
            looked = []
            await model.ok(item(9, feedback: "ok")) // no look: nothing to OK
            recorder.okLine = "Refused"
            await model.ok(item(7))
            return looked.sorted()
        }
        model.follow(chat, by: one) { looked.append("one") }
        model.follow(chat, by: two) { looked.append("two") }
        let shared = await looks()
        XCTAssertEqual(shared.count, 1, "one chat in two views is looked at once: \(shared)")

        model.follow(other, by: two) { looked.append("two") }
        let both = await looks()
        XCTAssertEqual(both, ["one", "two"])

        model.unfollow(by: one)
        let left = await looks()
        XCTAssertEqual(left, ["two"])

        // The goal's view moves to another session: the view that comes opens its chat before the one that goes closes.
        let next = UUID()
        model.move(to: 43, deps: deps(reads, recorder))
        model.follow(other, by: next) { looked.append("next") }
        model.unfollow(by: two)
        let moved = await looks()
        XCTAssertEqual(moved, ["next"])
        model.unfollow(by: next)
        XCTAssertFalse(model.isFollowed)
        withExtendedLifetime(other) {}
    }

    /// A decision judged elsewhere: the chat rereads before Progress, which runs the CLI.
    func testAMovedPanelRereadsTheChatBeforeProgress() async throws {
        let reads = Reads([.success(snapshot()), .success(snapshot(items: [item(7, feedback: "ok")]))])
        let recorder = Recorder()
        recorder.progress = [try .success(progress())]
        let ticks = OSAllocatedUnfairLock(initialState: 0)
        let model = model(reads, recorder) { _ in
            let count = ticks.withLock { $0 += 1; return $0 }
            if count > 1 { throw CancellationError() }
        }
        var progressReadsAtFollow: [Int] = []
        model.follow(chat, by: UUID()) { progressReadsAtFollow.append(recorder.progressReads) }
        await model.watch()
        XCTAssertEqual(progressReadsAtFollow, [1], "after the first Progress only")
        XCTAssertEqual(recorder.progressReads, 2)
    }

    func testOKRefusedOrNotSavedShowsItsLine() async throws {
        let (model, reads, recorder) = try await ready()
        recorder.okLine = WatchmanJournalCopy.judgedElsewhere
        let before = reads.count
        var follows = 0
        model.follow(chat, by: UUID()) { follows += 1 }
        await model.ok(item(7))
        XCTAssertEqual(follows, 1, "the chat's copy may be the stale one")
        XCTAssertEqual(model.feedbackLines[7], WatchmanJournalCopy.judgedElsewhere)
        XCTAssertEqual(reads.count, before, "nothing stored, nothing to read again")
        XCTAssertTrue(model.offersFeedback(item(7)), "the button comes back")
        XCTAssertFalse(model.isOKd(item(7)))
        recorder.okLine = WatchmanJournalCopy.saveFailed("disk full")
        await model.ok(item(7))
        XCTAssertEqual(model.feedbackLines[7], WatchmanJournalCopy.saveFailed("disk full"))
        model.correct(item(7))
        XCTAssertNil(model.feedbackLines[7], "Correct… starts over")
    }

    // MARK: - Banners and the report

    func testCouldntJudgeBanner() async throws {
        let (model, _, _) = try await ready(snapshot(panel(judgeFailures: WatchmanGoalPanel.failuresShown)))
        XCTAssertTrue(model.judgeFailing)
        XCTAssertEqual(WatchmanSessionCopy.couldntJudge, "Couldn't judge · retry")
        let (fine, _, _) = try await ready(snapshot(panel(judgeFailures: WatchmanGoalPanel.failuresShown - 1)))
        XCTAssertFalse(fine.judgeFailing)
    }

    func testGoalReachedShowsReport() async throws {
        let (model, _, _) = try await ready(snapshot(panel(reachedAt: now, judgeFailures: 5)))
        XCTAssertTrue(model.isReached)
        XCTAssertFalse(model.judgeFailing, "a reached goal shows no judging trouble")
        let messages = [10, 11, 12, 13].map {
            ChatFeed.Message(id: $0, role: "assistant", text: "note \($0)", createdAt: now)
        }
        let marks: [Int64: WatchmanChatMark] = [
            10: .goalReached(handedAt: nil), 11: .decision(item: 7), 12: .goalReached(handedAt: nil)
        ]
        let shown = WatchmanFeed.messages(messages, marks: marks, reached: 12)
        XCTAssertEqual(shown.map(\.role), ["assistant", ChatMessageRow.systemRole, ChatMessageRow.systemRole, "assistant"],
                       "the newest report is the card, an older one stays a note, a decision is its line")
        let notReached = WatchmanFeed.messages(messages, marks: marks, reached: nil)
        XCTAssertEqual(notReached.map(\.role), ["assistant", ChatMessageRow.systemRole, "assistant", "assistant"],
                       "once the goal is written again the report is a note")
    }

    /// #2811 (P4): a task's review round still open is shown running, never done; a closed one passed or sent back.
    func testAnOpenReviewRoundIsNotShownDone() throws {
        func round(_ json: String) throws -> WatchmanProgress.Round {
            try JSONDecoder().decode(WatchmanProgress.Round.self, from: Data(json.utf8))
        }
        let open = WatchmanMarks.round(try round(#"{"start":"2026-12-10T08:00:00Z","sent_back":false}"#))
        XCTAssertNotEqual(open.0, "✓")
        XCTAssertNotEqual(open.1, Tone.success)
        let passed = WatchmanMarks.round(try round(#"{"start":"2026-12-10T08:00:00Z","end":"2026-12-10T09:00:00Z"}"#))
        XCTAssertEqual(passed.0, "✓")
        XCTAssertEqual(passed.1, Tone.success)
        let back = WatchmanMarks.round(
            try round(#"{"start":"2026-12-10T08:00:00Z","end":"2026-12-10T09:00:00Z","sent_back":true}"#))
        XCTAssertEqual(back.0, "✗")
        XCTAssertEqual(back.1, Tone.error)
    }
}

/// Holds the item reads of the reread test: the second decision's read, and the first one's reread once
/// `holdNext` is called, each until released (a release that comes first lets the read through);
/// `rereadStarted` returns once that reread is waiting.
private actor RereadGate {
    let first: Int64
    let second: Int64
    private var holding = false
    private var released: Set<Int64> = []
    private var waiting: [Int64: CheckedContinuation<Void, Never>] = [:]
    private var started: CheckedContinuation<Void, Never>?

    init(first: Int64, second: Int64) {
        self.first = first
        self.second = second
    }

    func holdNext() { holding = true }

    func pass(_ id: Int64) async {
        guard holding, id == first || id == second, !released.contains(id) else { return }
        if id == first {
            started?.resume()
            started = nil
        }
        await withCheckedContinuation { waiting[id] = $0 }
    }

    func rereadStarted() async {
        if waiting[first] != nil { return }
        await withCheckedContinuation { started = $0 }
    }

    func releaseSecond() { release(second) }
    func releaseFirst() { release(first) }

    private func release(_ id: Int64) {
        released.insert(id)
        waiting.removeValue(forKey: id)?.resume()
    }
}
