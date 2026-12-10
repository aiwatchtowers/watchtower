import GRDB
import ViewInspector
import WatchtowerCore
import WatchtowerTestSupport
import XCTest
@testable import WatchtowerDesktop

/// The goal part of the hand-over sheet (spec 2026-12-09-watchman-mode §3):
/// the model, what `WatchmanCenter` runs for it and what it reads.
@MainActor
final class WatchmanArmSheetTests: XCTestCase {
    private typealias Copy = WatchmanArmingCopy

    /// The CLI by verb ("check", "arm", "settings", "draft", "set").
    private final class Runner: CLIRunnerProtocol, @unchecked Sendable {
        private let lock = NSLock()
        private var calls: [(key: String, args: [String], stdin: String)] = []
        private var replies: [String: CLICapturedResult] = [
            "check": Runner.result(#"{"ok":true,"first_time":false}"#),
            "settings": Runner.result(WatchmanSetupFixtures.settings(autoMerge: "umbrella", source: "project")),
            "draft": Runner.result(#"{"goal":"Export works","criteria":["CSV opens","Tests pass"]}"#)
        ]
        private var gates: [String: (entered: AsyncGate, open: AsyncGate)] = [:]
        private var effects: [String: @Sendable () -> Void] = [:]

        static func result(_ json: String, _ code: Int32 = 0, _ stderr: String = "") -> CLICapturedResult {
            CLICapturedResult(stdout: Data(json.utf8), exitCode: code, stderr: stderr)
        }

        func reply(_ key: String, _ json: String, exitCode: Int32 = 0, stderr: String = "") {
            lock.withLock { replies[key] = Self.result(json, exitCode, stderr) }
        }

        /// The next call of `key` waits for `open`.
        func hold(_ key: String) -> (entered: AsyncGate, open: AsyncGate) {
            let pair = (entered: AsyncGate(), open: AsyncGate())
            lock.withLock { gates[key] = pair }
            return pair
        }

        /// What the CLI writes before `key` answers.
        func on(_ key: String, _ effect: @escaping @Sendable () -> Void) { lock.withLock { effects[key] = effect } }

        func args(_ key: String) -> [[String]] { lock.withLock { calls.filter { $0.key == key }.map(\.args) } }

        func sent(_ key: String) throws -> NSDictionary {
            let text = lock.withLock { calls.last { $0.key == key }?.stdin }
            return try XCTUnwrap(JSONSerialization.jsonObject(with: Data(XCTUnwrap(text).utf8)) as? NSDictionary)
        }

        func run(args: [String]) async throws -> Data { Data(#"{"ok":true,"workbenches":[],"armed":[]}"#.utf8) }

        func capture(args: [String], timeout: TimeInterval) async throws -> CLICapturedResult {
            try await capture(args: args, stdin: Data(), timeout: timeout)
        }

        func capture(args: [String], stdin: Data, timeout: TimeInterval) async throws -> CLICapturedResult {
            let key = args.contains("--check") ? "check" : args[1] == "goal" ? args[2] : args[1]
            let gate = lock.withLock {
                calls.append((key, args, String(bytes: stdin, encoding: .utf8) ?? ""))
                return gates.removeValue(forKey: key)
            }
            if let gate {
                gate.entered.release()
                await gate.open.wait()
            }
            lock.withLock { effects[key] }?()
            return lock.withLock { replies[key] } ?? Self.result(#"{"ok":true}"#)
        }
    }

    /// The stored goal as the test moves it.
    private final class Store: @unchecked Sendable {
        private let lock = NSLock()
        private var value: Result<WatchmanGoalSnapshot?, Error>
        init(_ snapshot: WatchmanGoalSnapshot) { value = .success(snapshot) }
        func set(_ snapshot: WatchmanGoalSnapshot?) { lock.withLock { value = .success(snapshot) } }
        func fail(_ error: Error) { lock.withLock { value = .failure(error) } }
        func read() throws -> WatchmanGoalSnapshot? { try lock.withLock { try value.get() } }
    }

    nonisolated private static let bare = WatchmanGoalSnapshot(
        sessionID: 5, workbenchID: 1, sessionTarget: 9, text: "Export\nsettings")
    nonisolated private static let stored = goal("Ship it", ["Tests pass"], revision: 3)

    nonisolated private static func goal(
        _ goal: String, _ criteria: [String], revision: Int, target: Int64 = 9, ownRow: Bool = false
    ) -> WatchmanGoalSnapshot {
        WatchmanGoalSnapshot(sessionID: 5, workbenchID: 1, sessionTarget: target, text: "Export settings", goal: goal,
                             criteria: criteria, revision: revision, ownRow: ownRow)
    }

    private func center(_ runner: Runner, _ store: Store) -> WatchmanCenter {
        let center = WatchmanCenter(runner: runner)
        center.readGoalSnapshot = { _, _ in try store.read() }
        return center
    }

    /// The hand-over sheet of session 5 and its model.
    private func opened(_ center: WatchmanCenter) async throws -> WatchmanArmSheetModel {
        await center.handTo(.session(5), workbench: "acme-web", title: "Export settings")
        return try XCTUnwrap(center.sheet?.goal)
    }

    private func texts(_ model: WatchmanArmSheetModel) -> [String] { model.criteria.map(\.text) }

    private func add(_ text: String, to model: WatchmanArmSheetModel) throws {
        model.setCriterion(try XCTUnwrap(model.addCriterion()), text)
    }

    // MARK: - The draft

    /// The sheet is open at once with the target's text; the draft then
    /// fills both fields.
    func testDraftFills() async throws {
        let runner = Runner()
        let gate = runner.hold("draft")
        let model = try await opened(center(runner, Store(Self.bare)))
        XCTAssertEqual(model.goal, "Export settings", "one line")
        XCTAssertEqual(texts(model), [])
        XCTAssertEqual(model.draft, .running)
        await gate.entered.wait()
        gate.open.release()
        await model.draftTask?.value
        XCTAssertEqual(model.goal, "Export works")
        XCTAssertEqual(texts(model), ["CSV opens", "Tests pass"])
        XCTAssertEqual(model.draft, .none)
        XCTAssertTrue(model.canSave)
        XCTAssertEqual(runner.args("draft"), [["watchman", "goal", "draft", "--target", "9", "--json"]])
    }

    func testDraftOfASessionWithoutATarget() async throws {
        let runner = Runner()
        let store = Store(WatchmanGoalSnapshot(sessionID: 5, workbenchID: 1, text: "one"))
        let model = try await opened(center(runner, store))
        await model.draftTask?.value
        XCTAssertEqual(runner.args("draft"), [["watchman", "goal", "draft", "--session", "5", "--json"]])
    }

    func testDraftFailureKeepsFields() async throws {
        for reply in [("", Int32(1), "error: timed out"), ("not json", 0, "")] {
            let runner = Runner()
            runner.reply("draft", reply.0, exitCode: reply.1, stderr: reply.2)
            let model = try await opened(center(runner, Store(Self.bare)))
            try add("Mine", to: model)
            await model.draftTask?.value
            XCTAssertEqual(model.draft, .failed)
            XCTAssertEqual(model.goal, "Export settings")
            XCTAssertEqual(texts(model), ["Mine"])
            XCTAssertTrue(model.canSave)
        }
        XCTAssertEqual(Copy.draftFailed, "Couldn't draft — write them yourself")
    }

    /// A draft that returns after Hand over, after the sheet closed, or over
    /// typed text.
    func testLateDraftDropped() async throws {
        let runner = Runner()
        runner.reply("arm", #"{"ok":false,"error":"database is locked"}"#, exitCode: 1)
        var gate = runner.hold("draft")
        let center = center(runner, Store(Self.bare))
        var model = try await opened(center)
        await gate.entered.wait()
        try add("Mine", to: model)
        var task = try XCTUnwrap(model.draftTask)
        await center.confirmShown()
        gate.open.release()
        await task.value
        XCTAssertEqual(model.goal, "Export settings", "after Hand over")
        XCTAssertEqual(texts(model), ["Mine"])
        XCTAssertEqual(model.draft, .none)
        center.sheet = nil

        gate = runner.hold("draft")
        model = try await opened(center)
        await gate.entered.wait()
        task = try XCTUnwrap(model.draftTask)
        center.sheet = nil
        XCTAssertTrue(model.isClosed)
        gate.open.release()
        await task.value
        XCTAssertEqual(model.goal, "Export settings", "after closing")
        XCTAssertEqual(texts(model), [])
        XCTAssertNil(center.sheet)

        gate = runner.hold("draft")
        model = try await opened(center)
        await gate.entered.wait()
        model.goal = "My goal"
        model.addCriterion()
        gate.open.release()
        await model.draftTask?.value
        XCTAssertEqual(model.goal, "My goal", "typed text stays")
        XCTAssertEqual(texts(model), ["CSV opens", "Tests pass"], "the list nobody wrote in is filled")
    }

    func testExistingGoalOpensWithoutDraft() async throws {
        let runner = Runner()
        let center = center(runner, Store(Self.stored))
        let model = try await opened(center)
        XCTAssertEqual(model.goal, "Ship it")
        XCTAssertEqual(texts(model), ["Tests pass"])
        XCTAssertNil(model.draftTask)
        XCTAssertTrue(model.canSave)
        await center.confirmShown()
        XCTAssertNil(center.sheet)
        XCTAssertEqual(runner.args("draft"), [])
        XCTAssertEqual(try runner.sent("arm"), [
            "target_id": 9, "goal": "Ship it", "criteria": ["Tests pass"], "revision": 3
        ] as NSDictionary)
    }

    // MARK: - The fields

    func testHandOverDisabledUntilGoalAndCriterion() async throws {
        let runner = Runner()
        runner.reply("draft", "", exitCode: 1)
        let center = center(runner, Store(Self.bare))
        let model = try await opened(center)
        await model.draftTask?.value
        let content = try XCTUnwrap(center.sheet?.content)
        func disabled() throws -> Bool {
            try WatchmanArmSheet(content: content, goal: model, onCancel: {}, onConfirm: { _ in })
                .inspect().find(button: "Hand over").isDisabled()
        }
        XCTAssertTrue(try disabled(), "no criterion")
        try add("  ", to: model)
        XCTAssertTrue(try disabled(), "a blank one")
        await center.confirmShown()
        XCTAssertEqual(runner.args("arm"), [])
        model.setCriterion(model.criteria[0].id, "Tests pass")
        XCTAssertFalse(try disabled())
        model.goal = " \n"
        XCTAssertTrue(try disabled(), "no goal")
    }

    /// What Go would refuse is said before the press.
    func testLimitsAreGos() throws {
        let model = WatchmanArmSheetModel(snapshot: Self.stored, save: .handOver, merging: .none)
        model.goal = String(repeating: "я", count: 500) + "  "
        XCTAssertTrue(model.canSave)
        model.goal += "x"
        XCTAssertEqual(model.goalProblem, Copy.goalTooLong(503))
        XCTAssertFalse(model.canSave)
        model.goal = "Ship it"
        try add(" Tests pass ", to: model)
        XCTAssertEqual(model.criteriaProblem, "Criterion repeats: Tests pass")
        model.setCriterion(model.criteria[1].id, String(repeating: "x", count: 301))
        XCTAssertEqual(model.criteriaProblem, Copy.criterionTooLong(301))
        model.setCriterion(model.criteria[1].id, "2")
        for index in 3...12 { try add("\(index)", to: model) }
        XCTAssertFalse(model.canAdd)
        XCTAssertNil(model.addCriterion())
        XCTAssertTrue(model.canSave)
    }

    func testCriteriaAddMoveRemove() throws {
        let model = WatchmanArmSheetModel(snapshot: Self.goal("G", ["a", "b", "c"], revision: 1), save: .handOver, merging: .none)
        let ids = model.criteria.map(\.id)
        model.moveCriterion(ids[0], to: ids[2])
        XCTAssertEqual(texts(model), ["b", "c", "a"])
        model.moveCriterion(ids[0], to: ids[1])
        XCTAssertEqual(texts(model), ["a", "b", "c"])
        model.moveCriterion(UUID(), to: ids[1])
        model.removeCriterion(ids[1])
        XCTAssertEqual(texts(model), ["a", "c"])
        let new = model.addCriterion()
        XCTAssertEqual(model.addCriterion(), new, "one empty row at the end")
        XCTAssertEqual(model.trimmedCriteria, ["a", "c"])
    }

    // MARK: - Who merges

    func testMergingPickerOnlyOnFirstHandOver() async throws {
        let runner = Runner()
        runner.reply("settings", WatchmanSetupFixtures.settings(autoMerge: "all", source: "default", preFill: "umbrella"))
        let center = center(runner, Store(Self.stored))
        center.openProjectSettings = { _ in }
        func view() throws -> WatchmanArmSheet {
            let sheet = try XCTUnwrap(center.sheet)
            return WatchmanArmSheet(content: sheet.content, goal: sheet.goal, onProjectSettings: { _ in },
                                    onCancel: {}, onConfirm: { _ in })
        }
        var model = try await opened(center)
        XCTAssertEqual(runner.args("settings"), [["watchman", "settings", "get", "--workbench", "1", "--json"]])
        XCTAssertEqual(model.merging, .ask)
        XCTAssertEqual(model.mergePick, .umbrella)
        XCTAssertNoThrow(try view().inspect().find(text: "Who merges on this project"))
        XCTAssertNoThrow(try view().inspect().find(ViewType.Picker.self))
        model.mergePick = .off
        await center.confirmShown()
        XCTAssertEqual(try runner.sent("arm")["auto_merge"] as? String, "off")

        runner.reply("settings", WatchmanSetupFixtures.settings(autoMerge: "off", source: "project"))
        model = try await opened(center)
        XCTAssertEqual(model.merging, .fixed(.off))
        XCTAssertThrowsError(try view().inspect().find(ViewType.Picker.self))
        XCTAssertNoThrow(try view().inspect().find(text: Copy.mergingLine(.off)))
        XCTAssertNoThrow(try view().inspect().find(text: "Project settings"))
        await center.confirmShown()
        XCTAssertNil(try runner.sent("arm")["auto_merge"])

        // Unread: said, never asked, never sent.
        runner.reply("settings", "", exitCode: 1, stderr: "error: locked")
        model = try await opened(center)
        XCTAssertEqual(model.merging, .unread("error: locked"))
        XCTAssertNoThrow(try view().inspect().find(text: Copy.mergingUnread("error: locked")))
        await center.confirmShown()
        XCTAssertNil(try runner.sent("arm")["auto_merge"])
    }

    /// Project settings closes the sheet; the next one has what was typed,
    /// unless the goal moved on meanwhile.
    func testProjectSettingsKeepsWhatWasTyped() async throws {
        let store = Store(Self.stored)
        let center = center(Runner(), store)
        var visited: [Int64] = []
        center.openProjectSettings = { visited.append($0) }
        var model = try await opened(center)
        model.goal = "Typed"
        center.leaveForProjectSettings(token: try XCTUnwrap(center.sheet?.token), instruction: "only task 3")
        XCTAssertNil(center.sheet)
        XCTAssertEqual(visited, [1])
        model = try await opened(center)
        XCTAssertEqual(model.goal, "Typed")
        XCTAssertEqual(center.sheet?.instruction, "only task 3")

        center.leaveForProjectSettings(token: try XCTUnwrap(center.sheet?.token), instruction: "only task 3")
        store.set(Self.goal("Elsewhere", ["x"], revision: 4))
        model = try await opened(center)
        XCTAssertEqual(model.goal, "Elsewhere")
    }

    // MARK: - The save

    func testCLIFailureKeepsSheetOpen() async throws {
        let runner = Runner()
        runner.reply("arm", #"{"ok":false,"error":"The session is finished"}"#, exitCode: 1)
        let center = center(runner, Store(Self.stored))
        let model = try await opened(center)
        let token = center.sheet?.token
        model.goal = "Typed"
        await center.confirmShown("only task 3")
        XCTAssertEqual(center.sheet?.token, token)
        XCTAssertEqual(center.sheetError, "Could not save: The session is finished")
        XCTAssertEqual(model.goal, "Typed")
        XCTAssertTrue(model.canSave)
        XCTAssertFalse(center.confirming)
        runner.reply("arm", #"{"ok":true}"#)
        await center.confirmShown("only task 3")
        XCTAssertNil(center.sheet)
        XCTAssertEqual(try runner.sent("arm")["instruction"] as? String, "only task 3")
    }

    /// The reply was lost: the database says whether it landed.
    func testLostReplyIsSettledByTheDatabase() async throws {
        let runner = Runner()
        let store = Store(Self.stored)
        runner.reply("arm", "", exitCode: -1)
        let center = center(runner, store)
        _ = try await opened(center)
        await center.confirmShown()
        XCTAssertEqual(center.sheetError, "Could not save: timed out", "nothing stored")
        runner.on("arm") { store.set(Self.goal("Ship it", ["Tests pass"], revision: 4, ownRow: true)) }
        await center.confirmShown()
        XCTAssertNil(center.sheet)
    }

    /// The goal or the session's target changed while the sheet was open:
    /// the typed text stays until the owner presses Reload.
    func testStaleKeepsTextUntilReload() async throws {
        let runner = Runner()
        let store = Store(Self.stored)
        runner.reply("arm", #"{"ok":false,"error":"Changed elsewhere — reload"}"#, exitCode: 1)
        let center = center(runner, store)
        let model = try await opened(center)
        let token = try XCTUnwrap(center.sheet?.token)
        model.goal = "Typed"
        await center.confirmShown()
        XCTAssertEqual(center.sheetError, "Changed elsewhere — reload")
        XCTAssertEqual(model.goal, "Typed")
        XCTAssertFalse(model.canSave)
        var reloads = 0
        let view = WatchmanArmSheet(content: try XCTUnwrap(center.sheet?.content), error: center.sheetError, goal: model,
                                    onReload: { reloads += 1 }, onCancel: {}, onConfirm: { _ in })
        XCTAssertThrowsError(try view.inspect().find(button: Copy.retry))
        try view.inspect().find(button: "Reload").tap()
        XCTAssertEqual(reloads, 1)

        struct Locked: Error {}
        store.fail(Locked())
        await center.reloadSheet(token: token)
        XCTAssertEqual(model.goal, "Typed", "a failed read changes nothing")
        XCTAssertTrue(model.isStale)

        store.set(Self.goal("Elsewhere", ["x"], revision: 7, target: 12))
        await center.reloadSheet(token: token)
        XCTAssertNil(center.sheetError)
        XCTAssertEqual(model.goal, "Elsewhere")
        runner.reply("arm", #"{"ok":true}"#)
        await center.confirmShown()
        XCTAssertEqual(try runner.sent("arm"), [
            "target_id": 12, "goal": "Elsewhere", "criteria": ["x"], "revision": 7
        ] as NSDictionary)
    }

    /// The new target has no goal: the owner's text goes on, the sheet's own
    /// gives way and is drafted again.
    func testReloadWithoutAStoredGoal() async throws {
        let moved = WatchmanGoalSnapshot(sessionID: 5, workbenchID: 1, sessionTarget: 12, text: "Other")
        let typed = WatchmanArmSheetModel(snapshot: Self.bare, save: .handOver, merging: .none)
        try add("Mine", to: typed)
        typed.markStale()
        XCTAssertFalse(typed.reload(moved))
        XCTAssertEqual(texts(typed), ["Mine"])
        XCTAssertEqual(typed.handOver(instruction: nil).targetID, 12)
        XCTAssertTrue(typed.canSave)
        let untouched = WatchmanArmSheetModel(snapshot: Self.bare, save: .handOver, merging: .none)
        XCTAssertTrue(untouched.reload(moved))
        XCTAssertEqual(untouched.goal, "Other")
    }

    func testDoubleClickRunsOneHandOver() async throws {
        let runner = Runner()
        let center = center(runner, Store(Self.stored))
        _ = try await opened(center)
        let token = try XCTUnwrap(center.sheet?.token)
        let gate = runner.hold("arm")
        let first = Task { await center.confirmSheet(token: token, instruction: "") }
        await gate.entered.wait()
        await center.confirmSheet(token: token, instruction: "")
        gate.open.release()
        await first.value
        XCTAssertEqual(runner.args("arm").count, 1)
        XCTAssertNil(center.sheet)
    }

    /// A read that fails, or finds no session, is never "no goal yet".
    func testUnreadGoalOpensNoSheet() async {
        struct Locked: LocalizedError { var errorDescription: String? { "locked" } }
        let store = Store(Self.stored)
        let runner = Runner()
        let center = center(runner, store)
        store.fail(Locked())
        await center.handTo(.session(5), workbench: "acme-web")
        XCTAssertNil(center.sheet)
        XCTAssertEqual(center.armNotices[.session(5)], "Could not read the goal: locked")
        XCTAssertTrue(center.armingHere.isEmpty)
        store.set(nil)
        await center.editGoal(sessionID: 5)
        XCTAssertNil(center.sheet)
        XCTAssertEqual(center.armNotices[.session(5)], Copy.goalReadFailed(Copy.sessionGone))
        XCTAssertEqual(runner.args("draft"), [])
    }

    // MARK: - Goal and criteria…

    /// An armed session's goal: `goal set` with the revision it opened on;
    /// the arming is not touched and nothing is drafted.
    func testEditGoalSavesTheGoalAlone() async throws {
        let runner = Runner()
        let store = Store(Self.goal("Ship it", ["Tests pass"], revision: 3, ownRow: true))
        let center = center(runner, store)
        await center.editGoal(sessionID: 5, title: "Export settings")
        let sheet = try XCTUnwrap(center.sheet)
        XCTAssertEqual([sheet.content.title, sheet.content.confirm], ["Goal and criteria", "Save"])
        XCTAssertEqual(sheet.content.subject, "#5 Export settings")
        let model = try XCTUnwrap(sheet.goal)
        XCTAssertNil(model.draftTask)
        try add("Docs", to: model)

        // The session moved to another target: not written to the old one.
        store.set(Self.goal("Other", ["x"], revision: 3, target: 12))
        await center.confirmShown()
        XCTAssertEqual(center.sheetError, Copy.changedElsewhere)
        XCTAssertEqual(runner.args("set"), [])

        store.set(Self.goal("Ship it", ["Tests pass"], revision: 4, ownRow: true))
        await center.reloadSheet(token: sheet.token)
        try add("Docs", to: model)
        await center.confirmShown()
        XCTAssertNil(center.sheet)
        XCTAssertEqual(runner.args("set"), [
            ["watchman", "goal", "set", "--target", "9", "--file", "-", "--revision", "4", "--json"]
        ])
        XCTAssertEqual(try runner.sent("set"), ["goal": "Ship it", "criteria": ["Tests pass", "Docs"]] as NSDictionary)
        XCTAssertEqual(runner.args("arm"), [])
    }

    /// Handed over before goals: drafted, and its Save is a hand-over, which
    /// keeps the arming and the stored instruction. Under an armed target
    /// only, the goal alone.
    func testEditGoalOfASessionWithoutOne() async throws {
        let runner = Runner()
        let store = Store(WatchmanGoalSnapshot(sessionID: 5, workbenchID: 1, text: "one", ownRow: true))
        let center = center(runner, store)
        await center.editGoal(sessionID: 5)
        let model = try XCTUnwrap(center.sheet?.goal)
        XCTAssertEqual(model.save, .handOver)
        await model.draftTask?.value
        await center.confirmShown("ignored")
        XCTAssertNil(center.sheet)
        XCTAssertEqual(try runner.sent("arm"), [
            "target_id": 0, "goal": "Export works", "criteria": ["CSV opens", "Tests pass"], "revision": 0
        ] as NSDictionary)

        store.set(Self.bare)
        await center.editGoal(sessionID: 5)
        XCTAssertEqual(center.sheet?.goal?.save, .goalOnly)
    }

    // MARK: - The database

    func testSnapshotReadsTheGoalAndHandOverFlipsThePane() async throws {
        let (pool, path) = try TestDatabase.createPool()
        addTeardownBlock { TestDatabase.cleanup(path: path) }
        let ids = try await pool.write { db -> (project: Int64, parent: Int64, child: Int64, session: Int64) in
            let project = try TestDatabase.insertWorkbench(db, folder: "/tmp/acme")
            let parent = try TestDatabase.insertWorkbenchTarget(db, projectID: project, text: "Parent")
            let child = try TestDatabase.insertWorkbenchTarget(db, projectID: project, text: "Child", parentID: parent)
            try TestDatabase.insertWatchmanGoal(db, target: parent, verdicts: ["met", "open"])
            let session = try TerminalSessionQueries.create(db, .init(
                projectID: project, kind: .claude, title: "one", folderPath: "/tmp/acme",
                claudeSessionID: UUID().uuidString.lowercased())).id
            return (project, parent, child, session)
        }
        func read(shown: Bool) async throws -> WatchmanGoalSnapshot? {
            try await pool.read { try WatchmanGoalQueries.snapshot($0, session: ids.session, shown: shown) }
        }
        var now = try await read(shown: false)
        XCTAssertEqual(now, WatchmanGoalSnapshot(sessionID: ids.session, workbenchID: ids.project, text: "one"))

        try await pool.write { try TestDatabase.setSessionTarget($0, session: ids.session, target: ids.child) }
        now = try await read(shown: true)
        XCTAssertEqual(now?.goalTarget, ids.child, "no armed target over it: its own")
        XCTAssertNil(now?.goal)
        try await pool.write { try TestDatabase.armWatchman($0, "target", ids.parent) }
        now = try await read(shown: true)
        XCTAssertEqual(now?.goalTarget, ids.parent)
        XCTAssertEqual(now?.sessionTarget, ids.child)
        XCTAssertEqual(now?.goal, "Ship it")
        XCTAssertEqual(now?.criteria, ["Criterion 0", "Criterion 1"])
        now = try await read(shown: false)
        XCTAssertEqual(now?.goalTarget, ids.child, "a hand-over writes the session's own")
        XCTAssertEqual(now?.text, "Child")
        XCTAssertEqual(now?.ownRow, false)
        try await pool.write {
            try $0.execute(sql: "DELETE FROM watchman_arming")
            try TestDatabase.setSessionTarget($0, session: ids.session, target: ids.parent)
        }

        let runner = Runner()
        runner.on("arm") { try? pool.write { try TestDatabase.armWatchman($0, "session", ids.session) } }
        let center = WatchmanCenter(runner: runner)
        center.readGoalSnapshot = { session, shown in
            try await pool.read { try WatchmanGoalQueries.snapshot($0, session: session, shown: shown) }
        }
        center.observeArming(pool: pool)
        await untilObserved { center.armings != nil }
        XCTAssertEqual(center.heldSessions, [])
        await center.handTo(.session(ids.session), workbench: "acme")
        await center.confirmShown()
        XCTAssertEqual(center.heldSessions, [ids.session], "the pane shows the Watchman view")

        try await pool.write {
            try $0.execute(sql: "UPDATE terminal_sessions SET delete_requested_at = '2026-12-10T00:00:00Z' WHERE id = ?",
                           arguments: [ids.session])
        }
        now = try await read(shown: false)
        XCTAssertNil(now)
    }
}
