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

    /// Holds every center until the test ends, as the app holds its own: a draft
    /// holds its center weakly and never calls the CLI once the center is gone.
    private var centers: [WatchmanCenter] = []

    override func tearDown() async throws {
        centers = []
        try await super.tearDown()
    }

    private func held(_ runner: CLIRunnerProtocol) -> WatchmanCenter {
        let center = WatchmanCenter(runner: runner)
        centers.append(center)
        return center
    }

    /// The CLI by verb ("check", "arm", "settings", "merge" = `settings set`, "draft",
    /// "set" = `goal set`).
    private final class Runner: CLIRunnerProtocol, @unchecked Sendable {
        private let lock = NSLock()
        private var calls: [(key: String, args: [String], stdin: String)] = []
        private var replies: [String: CLICapturedResult] = [
            "check": Runner.result(#"{"ok":true,"first_time":false}"#),
            "settings": Runner.result(WatchmanSetupFixtures.settings(autoMerge: "umbrella", source: "project")),
            "draft": Runner.result(#"{"goal":"Export works","criteria":["CSV opens","Tests pass"]}"#)
        ]
        private var modelOrigins: [CLIOrigin] = []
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

        var origins: [CLIOrigin] { lock.withLock { modelOrigins } }

        func sent(_ key: String) throws -> NSDictionary {
            let text = lock.withLock { calls.last { $0.key == key }?.stdin }
            return try XCTUnwrap(JSONSerialization.jsonObject(with: Data(XCTUnwrap(text).utf8)) as? NSDictionary)
        }

        func run(args: [String]) async throws -> Data { Data(#"{"ok":true,"workbenches":[],"armed":[]}"#.utf8) }

        /// The draft's entry: the protocol's default goes to `run`, past the
        /// gates and replies here.
        func captureModel(args: [String], origin: CLIOrigin, timeout: TimeInterval) async throws -> CLICapturedResult {
            lock.withLock { modelOrigins.append(origin) }
            return try await capture(args: args, timeout: timeout)
        }

        func capture(args: [String], timeout: TimeInterval) async throws -> CLICapturedResult {
            try await capture(args: args, stdin: Data(), timeout: timeout)
        }

        func capture(args: [String], stdin: Data, timeout: TimeInterval) async throws -> CLICapturedResult {
            let key = args.contains("--check") ? "check" : args[1] == "goal" ? args[2]
                : args[1] == "settings" && args[2] == "set" ? "merge" : args[1]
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
        scope: .session(5), workbenchID: 1, sessionTarget: 9, text: "Export\nsettings")
    nonisolated private static let stored = goal("Ship it", ["Tests pass"], revision: 3)

    nonisolated private static func goal(
        _ goal: String, _ criteria: [String], revision: Int, target: Int64 = 9, ownRow: Bool = false
    ) -> WatchmanGoalSnapshot {
        WatchmanGoalSnapshot(scope: .session(5), workbenchID: 1, sessionTarget: target, text: "Export settings", goal: goal,
                             criteria: criteria, revision: revision, ownRow: ownRow)
    }

    private func center(_ runner: Runner, _ store: Store) -> WatchmanCenter {
        let center = held(runner)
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
        XCTAssertEqual(runner.args("draft"), [["watchman", "goal", "draft", "--session", "5", "--target", "9", "--json"]])
        XCTAssertEqual(runner.origins, [.owner])
    }

    func testDraftOfASessionWithoutATarget() async throws {
        let runner = Runner()
        let store = Store(WatchmanGoalSnapshot(scope: .session(5), workbenchID: 1, text: "one"))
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
            XCTAssertEqual(runner.args("draft").count, 1, "the CLI was asked")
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

        runner.reply("settings", "", exitCode: 1, stderr: "error: locked")
        model = try await opened(center)
        XCTAssertEqual(model.merging, .unread("error: locked"))
        XCTAssertNoThrow(try view().inspect().find(text: Copy.mergingUnread("error: locked")))
    }

    /// A setting that was not read keeps Hand over off (who approves shares
    /// the read) and nothing is written; Retry reads both again: unset asks,
    /// set goes on.
    func testUnreadMergingHandsOverNothing() async throws {
        let writes = ["arm", "set", "merge"]
        for target in [false, true] {
            let runner = Runner()
            runner.reply("settings", "", exitCode: 1, stderr: "error: locked")
            let center = center(runner, Store(target ? Self.target("Ship it", ["Tests pass"], revision: 3) : Self.stored))
            func open() async throws -> WatchmanArmSheetModel {
                try await target ? openedTarget(center) : opened(center)
            }
            var model = try await open()
            model.goal = "Typed"
            XCTAssertFalse(model.canSave)
            await center.confirmShown()
            XCTAssertEqual(writes.flatMap(runner.args), [])
            runner.reply("settings", Self.unset)
            await center.retryReviews(token: try XCTUnwrap(center.sheet?.token))
            XCTAssertEqual(model.merging, .ask)
            XCTAssertEqual(model.mergePick, .umbrella)
            XCTAssertEqual(writes.flatMap(runner.args), [])
            XCTAssertEqual(model.goal, "Typed")
            center.sheet = nil

            runner.reply("settings", "", exitCode: 1)
            model = try await open()
            runner.reply("settings", WatchmanSetupFixtures.settings(autoMerge: "all", source: "project"))
            await center.retryReviews(token: try XCTUnwrap(center.sheet?.token))
            XCTAssertEqual(model.merging, .fixed(.all))
            await center.confirmShown()
            XCTAssertNil(center.sheet, "set: goes on")
            XCTAssertEqual(runner.args("arm").count, 1)
            XCTAssertEqual(runner.args("merge"), [])
        }
    }

    /// A goal's own save arms nothing, so it does not need the setting.
    func testGoalOnlySaveWithoutTheMergingSetting() async throws {
        let runner = Runner()
        runner.reply("settings", "", exitCode: 1)
        let center = center(runner, Store(Self.goal("Ship it", ["Tests pass"], revision: 3, ownRow: true)))
        await center.editGoal(sessionID: 5)
        await center.confirmShown()
        XCTAssertNil(center.sheet)
        XCTAssertEqual(runner.args("set").count, 1)
    }

    /// A session's hand-over: the project got another choice than the one
    /// picked. It is shown, nothing is sent, and the owner confirms again.
    func testMergingSetElsewhereAsksAgain() async throws {
        let runner = Runner()
        runner.reply("settings", Self.unset)
        let center = center(runner, Store(Self.stored))
        let model = try await opened(center)
        model.mergePick = .off
        runner.reply("settings", WatchmanSetupFixtures.settings(autoMerge: "all", source: "project"))
        await center.confirmShown()
        XCTAssertEqual(center.sheetError, Copy.mergingSetElsewhere)
        XCTAssertEqual(model.merging, .fixed(.all))
        XCTAssertEqual(runner.args("arm"), [])
        await center.confirmShown()
        XCTAssertNil(center.sheet)
        XCTAssertEqual(runner.args("arm").count, 1)
    }

    /// What stays the owner's follows the choice: with `all` in force the
    /// sheet does not promise him the merge to main.
    func testLimitsLineFollowsTheMergingChoice() throws {
        let content = WatchmanArmSheetContent(workbench: "acme-web", reply: WatchmanArmReply(protectionWarning: "x"))
        func mergesMain(_ model: WatchmanArmSheetModel) throws -> Bool {
            let view = try WatchmanArmSheet(content: content, goal: model, onCancel: {}, onConfirm: { _ in }).inspect()
            let all = (try? view.find(text: Copy.limitsLineMergesMain)) != nil
            XCTAssertEqual((try? view.find(text: Copy.limitsLine)) != nil, !all, "one of them")
            return all
        }
        let asked = WatchmanArmSheetModel(snapshot: Self.stored, save: .handOver, merging: .ask, mergePick: .umbrella)
        XCTAssertFalse(try mergesMain(asked))
        asked.mergePick = .all
        XCTAssertTrue(try mergesMain(asked))
        asked.mergePick = .off
        XCTAssertFalse(try mergesMain(asked))
        for (merging, want) in [(.fixed(.off), false), (.fixed(.umbrella), false), (.fixed(.all), true),
                                (.unread("x"), true), (.none, false)] as [(WatchmanArmSheetModel.Merging, Bool)] {
            XCTAssertEqual(try mergesMain(WatchmanArmSheetModel(snapshot: Self.stored, save: .handOver, merging: merging)), want)
        }
    }

    private func leave(_ center: WatchmanCenter, _ instruction: String = "") throws {
        center.leaveForProjectSettings(token: try XCTUnwrap(center.sheet?.token), instruction: instruction)
        XCTAssertNil(center.sheet)
    }

    /// Project settings closes the sheet; the next one has what was typed.
    /// Over a goal that moved on meanwhile it comes back stale.
    func testProjectSettingsKeepsWhatWasTyped() async throws {
        let store = Store(Self.stored)
        let center = center(Runner(), store)
        var visited: [Int64] = []
        center.openProjectSettings = { visited.append($0) }
        var model = try await opened(center)
        model.goal = "Typed"
        try leave(center, "only task 3")
        XCTAssertEqual(visited, [1])
        model = try await opened(center)
        XCTAssertEqual(model.goal, "Typed")
        XCTAssertEqual(center.sheet?.instruction, "only task 3")

        // Only the target's text and the arming changed: not the goal.
        try leave(center, "only task 3")
        store.set(WatchmanGoalSnapshot(scope: .session(5), workbenchID: 1, sessionTarget: 9, text: "Renamed", goal: "Ship it",
                                       criteria: ["Tests pass"], revision: 3, ownRow: true))
        model = try await opened(center)
        XCTAssertEqual(model.goal, "Typed")
        XCTAssertFalse(model.isStale)

        for moved in [Self.goal("Elsewhere", ["x"], revision: 4), Self.goal("Elsewhere", ["x"], revision: 4, target: 12)] {
            model.goal = "Typed"
            try leave(center)
            store.set(moved)
            model = try await opened(center)
            XCTAssertEqual(model.goal, "Typed", "the owner's text is never dropped in silence")
            XCTAssertTrue(model.isStale)
            XCTAssertEqual(center.sheetError, Copy.changedElsewhere)
            // A second trip to Project settings before Reload keeps it stale.
            try leave(center)
            model = try await opened(center)
            XCTAssertEqual(model.goal, "Typed")
            XCTAssertTrue(model.isStale, "a second trip never saves over the other goal")
            XCTAssertEqual(center.sheetError, Copy.changedElsewhere)
            await center.reloadSheet(token: try XCTUnwrap(center.sheet?.token))
            XCTAssertEqual(model.goal, "Elsewhere")
            XCTAssertNil(center.sheetError)
        }

        // Nothing typed: the fresh goal, and nothing to say.
        try leave(center)
        store.set(Self.goal("Newer", ["y"], revision: 5))
        model = try await opened(center)
        XCTAssertEqual(model.goal, "Newer")
        XCTAssertNil(center.sheetError)
    }

    /// The instruction of a hand-over sheet left for Project settings.
    func testProjectSettingsKeepsAChangedInstructionOnly() async throws {
        let runner = Runner()
        let center = center(runner, Store(Self.goal("Ship it", ["Tests pass"], revision: 3, ownRow: true)))
        let text = Text()
        center.readInstruction = { _ in text.value }
        center.openProjectSettings = { _ in }

        // Untouched: the text written elsewhere is shown, not cleared.
        _ = try await opened(center)
        try leave(center, "")
        text.value = "theirs"
        _ = try await opened(center)
        XCTAssertEqual(center.sheet?.instruction, "theirs")
        XCTAssertNil(center.sheet?.content.notice)

        // Typed, the stored one as it was. Goal and criteria… in between does not take it.
        try leave(center, "mine")
        await center.editGoal(sessionID: 5)
        XCTAssertEqual(center.sheet?.content.mode, .goal)
        try leave(center)
        _ = try await opened(center)
        XCTAssertEqual(center.sheet?.instruction, "mine")
        XCTAssertNil(center.sheet?.content.notice)

        // Both changed: the owner sees the other text before he replaces it.
        try leave(center, "mine")
        text.value = "theirs again"
        _ = try await opened(center)
        XCTAssertEqual(center.sheet?.instruction, "mine")
        XCTAssertEqual(center.sheet?.content.notice, Copy.instructionChanged("theirs again"))
        XCTAssertTrue(Copy.instructionChanged("theirs again").contains("theirs again"))
        await center.confirmShown("mine")
        XCTAssertEqual(try runner.sent("arm")["instruction"] as? String, "mine")
    }

    /// The stored instruction cannot be read on return: the typed one comes
    /// back with a line saying Hand over replaces what may be there.
    func testProjectSettingsInstructionUnreadOnReturn() async throws {
        let runner = Runner()
        let center = center(runner, Store(Self.goal("Ship it", ["Tests pass"], revision: 3, ownRow: true)))
        let text = Text()
        struct Locked: Error {}
        let fails = Text()
        center.readInstruction = { _ in
            if fails.value == "yes" { throw Locked() }
            return text.value
        }
        center.openProjectSettings = { _ in }
        _ = try await opened(center)
        try leave(center, "mine")
        fails.value = "yes"
        _ = try await opened(center)
        XCTAssertEqual(center.sheet?.instruction, "mine")
        XCTAssertEqual(center.sheet?.content.notice, Copy.instructionNotRead)
    }

    private final class Text: @unchecked Sendable {
        private let lock = NSLock()
        private var text = ""
        var value: String {
            get { lock.withLock { text } }
            set { lock.withLock { text = newValue } }
        }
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
        runner.on("arm") { store.set(Self.goal("Ship it", ["Tests pass"], revision: 4, target: 12, ownRow: true)) }
        await center.confirmShown()
        XCTAssertEqual(center.sheetError, "Could not save: timed out", "another target's")
        runner.on("arm") { store.set(Self.goal("Ship it", ["Tests pass"], revision: 4, ownRow: true)) }
        await center.confirmShown()
        XCTAssertNil(center.sheet)
    }

    /// A session without a target: only the one the hand-over made, titled
    /// with the goal, is its own.
    func testLostReplyOfASessionWithoutATarget() {
        let model = WatchmanArmSheetModel(
            snapshot: WatchmanGoalSnapshot(scope: .session(5), workbenchID: 1, text: "one"), save: .handOver, merging: .none)
        model.goal = " Ship it "
        XCTAssertNotNil(model.addCriterion())
        model.setCriterion(model.criteria[0].id, "Tests pass")
        func now(target: Int64, text: String) -> WatchmanGoalSnapshot {
            WatchmanGoalSnapshot(scope: .session(5), workbenchID: 1, sessionTarget: target, text: text, goal: "Ship it",
                                 criteria: ["Tests pass"], revision: 1, ownRow: true)
        }
        XCTAssertTrue(model.landed(in: now(target: 14, text: "Ship it")))
        XCTAssertFalse(model.landed(in: now(target: 14, text: "Another target")))
        XCTAssertFalse(model.landed(in: now(target: 0, text: "Ship it")))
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
        let moved = WatchmanGoalSnapshot(scope: .session(5), workbenchID: 1, sessionTarget: 12, text: "Other")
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

    /// Edit on the Watchman view opens the goal the view shows, read from the database: once the arming moved the
    /// sheet would land on another goal, so it is refused with "Changed elsewhere" and the view rereads.
    func testEditGoalFromTheViewOpensTheGoalOnScreen() async throws {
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
        let center = held(Runner())
        center.readGoalSnapshot = { scope, shown in
            try await pool.read { try WatchmanGoalQueries.snapshot($0, scope: scope, shown: shown) }
        }
        await center.editGoal(sessionID: session, goal: task)
        XCTAssertNil(center.sheet, "the view still shows the task's goal; the database moved on to the group's")
        XCTAssertEqual(center.armNotices[.session(session)], Copy.changedElsewhere)
        await center.editGoal(sessionID: session, goal: group)
        XCTAssertEqual(center.sheet?.goal?.goal, "Ship it", "the goal on screen")
    }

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
        let store = Store(WatchmanGoalSnapshot(scope: .session(5), workbenchID: 1, text: "one", ownRow: true))
        let center = center(runner, store)
        await center.editGoal(sessionID: 5)
        let model = try XCTUnwrap(center.sheet?.goal)
        XCTAssertEqual(model.save, .handOver)
        await model.draftTask?.value
        await center.confirmShown("ignored")
        XCTAssertNil(center.sheet)
        XCTAssertEqual(try runner.sent("arm"), [
            "target_id": 0, "goal": "Export works", "criteria": ["CSV opens", "Tests pass"], "revision": 0,
            "only_armed": true
        ] as NSDictionary)

        store.set(Self.bare)
        await center.editGoal(sessionID: 5)
        XCTAssertEqual(center.sheet?.goal?.save, .goalOnly)
        center.sheet = nil

        // Taken back, without a target: nowhere to keep a goal.
        store.set(WatchmanGoalSnapshot(scope: .session(5), workbenchID: 1, text: "one"))
        await center.editGoal(sessionID: 5)
        XCTAssertNil(center.sheet)
        XCTAssertEqual(center.armNotices[.session(5)], Copy.goalTakenBackNoTarget)
    }

    /// Goal and criteria… of a session handed over before goals, with typed text.
    private func openedFirstGoal(_ center: WatchmanCenter) async throws -> WatchmanArmSheetModel {
        await center.editGoal(sessionID: 5)
        let model = try XCTUnwrap(center.sheet?.goal)
        await model.draftTask?.value
        XCTAssertEqual(model.save, .handOver)
        model.goal = "Typed"
        return model
    }

    nonisolated private static func firstGoal(target: Int64, ownRow: Bool) -> WatchmanGoalSnapshot {
        WatchmanGoalSnapshot(scope: .session(5), workbenchID: 1, sessionTarget: target, text: "one", ownRow: ownRow)
    }

    /// Taken back while the sheet is open: Go refuses, the text stays, and
    /// Retry is not offered. Reload then saves the goal on the target alone;
    /// without a target there is nothing to press.
    func testEditGoalOfASessionTakenBackMeanwhile() async throws {
        for target in [Int64(9), 0] {
            let runner = Runner()
            let store = Store(Self.firstGoal(target: target, ownRow: true))
            let center = center(runner, store)
            let model = try await openedFirstGoal(center)
            store.set(Self.firstGoal(target: target, ownRow: false))
            runner.reply("arm", #"{"ok":false,"error":"This session was taken back after this — hand it over again if you mean to"}"#,
                         exitCode: 1)
            await center.confirmShown()
            XCTAssertEqual(try runner.sent("arm")["only_armed"] as? Bool, true)
            XCTAssertEqual(center.sheetError, target == 0 ? Copy.goalTakenBackNoTarget : Copy.goalTakenBack)
            XCTAssertEqual(model.goal, "Typed")
            XCTAssertFalse(model.canSave)
            let view = WatchmanArmSheet(content: try XCTUnwrap(center.sheet?.content), error: center.sheetError, goal: model,
                                        onCancel: {}, onConfirm: { _ in })
            XCTAssertThrowsError(try view.inspect().find(button: Copy.retry))
            XCTAssertEqual((try? view.inspect().find(button: Copy.reload)) != nil, target != 0)

            await center.reloadSheet(token: try XCTUnwrap(center.sheet?.token))
            XCTAssertEqual(model.goal, "Typed")
            await center.confirmShown()
            XCTAssertEqual(runner.args("arm").count, 1, "never armed again")
            if target == 0 {
                XCTAssertEqual(center.sheetError, Copy.goalTakenBackNoTarget)
                XCTAssertEqual(runner.args("set"), [])
            } else {
                XCTAssertNil(center.sheet)
                XCTAssertEqual(runner.args("set"), [Self.setGoal(revision: 0)])
            }
        }
    }

    /// Reload decides again what Save runs: a goal that appeared, the
    /// session's own or an armed parent's, is written alone.
    func testReloadDecidesTheSaveAgain() async throws {
        let parents = WatchmanGoalSnapshot(scope: .session(5), workbenchID: 1, sessionTarget: 9, goalTarget: 4, text: "one",
                                           goal: "Parent's", criteria: ["x"], revision: 6, ownRow: true)
        for now in [Self.goal("Appeared", ["x"], revision: 6, ownRow: true), parents] {
            let runner = Runner()
            runner.reply("settings", Self.unset)
            runner.reply("arm", #"{"ok":false,"error":"Changed elsewhere — reload"}"#, exitCode: 1)
            let store = Store(Self.firstGoal(target: 9, ownRow: true))
            let center = center(runner, store)
            let model = try await openedFirstGoal(center)
            XCTAssertEqual(model.merging, .ask)
            store.set(now)
            await center.confirmShown()
            XCTAssertTrue(model.isStale)
            await center.reloadSheet(token: try XCTUnwrap(center.sheet?.token))
            XCTAssertEqual(model.save, .goalOnly)
            XCTAssertEqual(model.merging, .fixed(.off), "a goal alone asks nothing")
            XCTAssertEqual(model.goal, now.goal)
            await center.confirmShown()
            XCTAssertNil(center.sheet)
            XCTAssertEqual(runner.args("arm").count, 1)
            XCTAssertEqual(runner.args("set"), [[
                "watchman", "goal", "set", "--target", String(now.goalTarget), "--file", "-", "--revision", "6", "--json"
            ]])
        }
    }

    /// The other way: the session went to a target without a goal, so Save
    /// is a hand-over now and asks who merges.
    func testReloadIntoAHandOverAsksWhoMerges() async throws {
        let runner = Runner()
        runner.reply("settings", Self.unset)
        let store = Store(Self.goal("Ship it", ["Tests pass"], revision: 3, ownRow: true))
        let center = center(runner, store)
        await center.editGoal(sessionID: 5)
        let model = try XCTUnwrap(center.sheet?.goal)
        store.set(Self.firstGoal(target: 12, ownRow: true))
        await center.confirmShown()
        await center.reloadSheet(token: try XCTUnwrap(center.sheet?.token))
        await model.draftTask?.value
        XCTAssertEqual(model.save, .handOver)
        XCTAssertEqual(model.merging, .ask)
        XCTAssertEqual(model.mergePick, .umbrella)
        await center.confirmShown()
        XCTAssertEqual(try runner.sent("arm")["auto_merge"] as? String, "umbrella")
    }

    // MARK: - A target

    nonisolated private static func target(
        _ goal: String? = nil, _ criteria: [String] = [], revision: Int = 0, ownRow: Bool = false
    ) -> WatchmanGoalSnapshot {
        WatchmanGoalSnapshot(scope: .target(9), workbenchID: 1, sessionTarget: 9, text: "Export settings", goal: goal,
                             criteria: criteria, revision: revision, ownRow: ownRow)
    }

    private static let armTarget = ["watchman", "arm", "--target", "9", "--json"]

    private static func setGoal(revision: Int) -> [String] {
        ["watchman", "goal", "set", "--target", "9", "--file", "-", "--revision", String(revision), "--json"]
    }

    private func openedTarget(_ center: WatchmanCenter) async throws -> WatchmanArmSheetModel {
        await center.handTo(.target(9), workbench: "acme-web", title: "Export settings")
        let model = try XCTUnwrap(center.sheet?.goal)
        await model.draftTask?.value
        return model
    }

    func testTargetDraftsThenWritesTheGoalAndArms() async throws {
        let runner = Runner()
        let store = Store(Self.target())
        let center = center(runner, store)
        _ = try await openedTarget(center)
        XCTAssertEqual(runner.args("draft"), [["watchman", "goal", "draft", "--target", "9", "--json"]])
        runner.on("arm") { XCTAssertEqual(runner.args("set").count, 1, "the goal first") }
        await center.confirmShown()
        XCTAssertNil(center.sheet)
        XCTAssertEqual(runner.args("set"), [Self.setGoal(revision: 0)])
        XCTAssertEqual(try runner.sent("set"), ["goal": "Export works", "criteria": ["CSV opens", "Tests pass"]] as NSDictionary)
        XCTAssertEqual(runner.args("arm"), [Self.armTarget])
        XCTAssertTrue(center.armingHere.isEmpty)

        // Stored as shown: only the arm, with the instruction.
        store.set(Self.target("Ship it", ["Tests pass"], revision: 3))
        _ = try await openedTarget(center)
        await center.confirmShown("only task 3")
        XCTAssertNil(center.sheet)
        XCTAssertEqual(runner.args("set").count, 1)
        XCTAssertEqual(runner.args("arm").last, ["watchman", "arm", "--target", "9", "--instructions-file", "-", "--json"])
    }

    /// The second write failed: the goal stays, nothing is armed, Retry only
    /// arms; a later edit is written over the new revision.
    func testTargetArmFailureKeepsTheSavedGoal() async throws {
        let runner = Runner()
        let store = Store(Self.target("Ship it", ["Tests pass"], revision: 3))
        runner.on("set") { store.set(Self.target("Typed", ["Tests pass"], revision: 4)) }
        runner.reply("arm", #"{"ok":false,"error":"database is locked"}"#, exitCode: 1)
        let center = center(runner, store)
        let model = try await openedTarget(center)
        let token = center.sheet?.token
        model.goal = "Typed"
        await center.confirmShown()
        XCTAssertEqual(center.sheet?.token, token)
        XCTAssertEqual(center.sheetError, "Could not save: database is locked")
        XCTAssertEqual(model.goal, "Typed")
        await center.confirmShown()
        XCTAssertEqual(runner.args("set"), [Self.setGoal(revision: 3)], "Retry does not write the goal again")
        XCTAssertEqual(runner.args("arm").count, 2)

        model.goal = "Typed more"
        runner.on("set") { store.set(Self.target("Typed more", ["Tests pass"], revision: 5)) }
        runner.reply("arm", #"{"ok":true}"#)
        await center.confirmShown()
        XCTAssertNil(center.sheet)
        XCTAssertEqual(runner.args("set").last, Self.setGoal(revision: 4))

        // The app quit between the writes: the next sheet has that goal.
        let next = try await openedTarget(center)
        XCTAssertEqual(next.goal, "Typed more")
        XCTAssertNil(next.draftTask)
    }

    /// The first write failed or was stale: no arm runs.
    func testTargetGoalFailureArmsNothing() async throws {
        let runner = Runner()
        let store = Store(Self.target("Ship it", ["Tests pass"], revision: 3))
        let center = center(runner, store)
        let model = try await openedTarget(center)
        let token = try XCTUnwrap(center.sheet?.token)
        model.goal = "Typed"
        runner.reply("set", "", exitCode: 1, stderr: "error: disk full")
        await center.confirmShown()
        XCTAssertEqual(center.sheetError, "Could not save: error: disk full")
        XCTAssertTrue(model.canSave)

        runner.reply("set", #"{"ok":false,"error":"Changed elsewhere — reload"}"#, exitCode: 1)
        await center.confirmShown()
        XCTAssertEqual(center.sheetError, "Changed elsewhere — reload")
        XCTAssertEqual(model.goal, "Typed")
        XCTAssertTrue(model.isStale)
        XCTAssertEqual(runner.args("arm"), [])

        store.set(Self.target("Elsewhere", ["x"], revision: 4))
        await center.reloadSheet(token: token)
        XCTAssertEqual(model.goal, "Elsewhere")
        // Nothing to write, but it moved on again: not armed on a goal he did not see.
        store.set(Self.target("Again", ["y"], revision: 5))
        await center.confirmShown()
        XCTAssertEqual(center.sheetError, "Changed elsewhere — reload")
        XCTAssertEqual(runner.args("arm"), [])
        XCTAssertEqual(runner.args("set").count, 2)
    }

    /// Lost replies are settled by the database, each write on its own.
    func testTargetLostReplies() async throws {
        let runner = Runner()
        let store = Store(Self.target("Ship it", ["Tests pass"], revision: 3))
        runner.reply("set", "", exitCode: -1)
        runner.reply("arm", "", exitCode: -1)
        runner.on("set") { store.set(Self.target("Typed", ["Tests pass"], revision: 4)) }
        let center = center(runner, store)
        try await openedTarget(center).goal = "Typed"
        await center.confirmShown()
        XCTAssertEqual(center.sheetError, "Could not save: timed out", "the goal landed, the arm did not")
        XCTAssertEqual(runner.args("arm").count, 1)
        runner.on("arm") { store.set(Self.target("Typed", ["Tests pass"], revision: 4, ownRow: true)) }
        await center.confirmShown()
        XCTAssertNil(center.sheet)
        XCTAssertEqual(runner.args("set").count, 1)
    }

    /// The sheet went away during the goal's write: the goal stays, no arm.
    func testTargetSheetGoneMidwayArmsNothing() async throws {
        let runner = Runner()
        let center = center(runner, Store(Self.target("Ship it", ["Tests pass"], revision: 3)))
        try await openedTarget(center).goal = "Typed"
        let gate = runner.hold("set")
        let confirm = Task { await center.confirmShown() }
        await gate.entered.wait()
        center.sheet = nil
        gate.open.release()
        await confirm.value
        XCTAssertEqual(runner.args("arm"), [])
        XCTAssertTrue(center.armingHere.isEmpty)
    }

    /// A first choice of who merges is stored before the arm; one that fails
    /// arms nothing.
    func testTargetMergingChoice() async throws {
        let runner = Runner()
        let mine = WatchmanSetupFixtures.settings(autoMerge: "all", source: "project")
        runner.reply("settings", Self.unset)
        runner.reply("merge", "", exitCode: 1, stderr: "error: locked")
        let center = center(runner, Store(Self.target("Ship it", ["Tests pass"], revision: 3)))
        let model = try await openedTarget(center)
        XCTAssertEqual(model.merging, .ask)
        model.mergePick = .all
        await center.confirmShown()
        XCTAssertEqual(center.sheetError, "Could not save: error: locked")
        XCTAssertEqual(model.merging, .ask)
        XCTAssertEqual(runner.args("arm"), [])

        runner.reply("merge", "Watchman settings of workbench 1 saved.")
        runner.on("merge") { runner.reply("settings", mine) }
        runner.reply("arm", #"{"ok":false,"error":"database is locked"}"#, exitCode: 1)
        await center.confirmShown()
        XCTAssertEqual(runner.args("merge").last, [
            "watchman", "settings", "set", "--workbench", "1", "--set", "auto_merge=all", "--if-unset", "--json"
        ])
        XCTAssertEqual(model.merging, .fixed(.all), "stored: not asked again")
        runner.reply("arm", #"{"ok":true}"#)
        await center.confirmShown()
        XCTAssertNil(center.sheet)
        XCTAssertEqual(runner.args("merge").count, 2)
    }

    /// A choice made elsewhere between the confirm's read and its write wins:
    /// the sheet shows it and the owner confirms again.
    func testTargetMergingChosenElsewhereWins() async throws {
        let runner = Runner()
        let theirs = WatchmanSetupFixtures.settings(autoMerge: "off", source: "project")
        runner.reply("settings", Self.unset)
        runner.reply("merge", #"Nothing saved: auto_merge of workbench 1 is already set and stays "off"."#)
        runner.on("merge") { runner.reply("settings", theirs) }
        let center = center(runner, Store(Self.target("Ship it", ["Tests pass"], revision: 3)))
        let model = try await openedTarget(center)
        model.mergePick = .all
        await center.confirmShown()
        XCTAssertEqual(runner.args("arm"), [])
        XCTAssertEqual(model.merging, .fixed(.off))
        XCTAssertEqual(center.sheetError, Copy.mergingSetElsewhere)
        await center.confirmShown()
        XCTAssertNil(center.sheet)
        XCTAssertEqual(runner.args("arm"), [Self.armTarget])
        XCTAssertEqual(runner.args("merge").count, 1)
    }

    /// The choice was stored, its read-back failed, and the owner picked
    /// another before Retry: not armed with the first one.
    func testTargetMergingPickChangedBeforeRetry() async throws {
        let runner = Runner()
        runner.reply("settings", Self.unset)
        runner.on("merge") { runner.reply("settings", "", exitCode: 1, stderr: "error: locked") }
        let center = center(runner, Store(Self.target("Ship it", ["Tests pass"], revision: 3)))
        let model = try await openedTarget(center)
        model.mergePick = .all
        await center.confirmShown()
        XCTAssertEqual(center.sheetError, Copy.mergingUnread("error: locked"))
        model.mergePick = .off
        runner.reply("settings", WatchmanSetupFixtures.settings(autoMerge: "all", source: "project"))
        await center.confirmShown()
        XCTAssertEqual(runner.args("arm"), [])
        XCTAssertEqual(model.merging, .fixed(.all))
        XCTAssertEqual(center.sheetError, Copy.mergingSetElsewhere)
        await center.confirmShown()
        XCTAssertNil(center.sheet)
        XCTAssertEqual(runner.args("arm"), [Self.armTarget])
    }

    /// A lost reply is settled by what is stored; an unread or reset setting
    /// arms nothing.
    func testTargetMergingReadBack() async throws {
        let runner = Runner()
        let mine = WatchmanSetupFixtures.settings(autoMerge: "umbrella", source: "project")
        runner.reply("settings", Self.unset)
        let center = center(runner, Store(Self.target("Ship it", ["Tests pass"], revision: 3)))
        let model = try await openedTarget(center)
        await center.confirmShown()
        XCTAssertEqual(center.sheetError, Copy.mergingUnset)
        runner.reply("settings", "", exitCode: 1, stderr: "error: locked")
        await center.confirmShown()
        XCTAssertEqual(center.sheetError, Copy.mergingUnread("error: locked"))
        XCTAssertEqual(model.merging, .ask)
        XCTAssertEqual(runner.args("arm"), [])

        runner.reply("merge", "", exitCode: -1)
        runner.reply("settings", Self.unset)
        runner.on("merge") { runner.reply("settings", mine) }
        await center.confirmShown()
        XCTAssertNil(center.sheet)
        XCTAssertEqual(runner.args("arm"), [Self.armTarget])
    }

    private static let unset = WatchmanSetupFixtures.settings(autoMerge: "off", source: "default", preFill: "umbrella")

    // MARK: - The tray

    /// The ready sessions as the test moves them, and how others stand; any
    /// other has no goal.
    private final class Goals: @unchecked Sendable {
        private let lock = NSLock()
        private var standings: [Int64: WatchmanTrayStanding]?
        init(_ ids: Set<Int64>, _ others: [Int64: WatchmanTrayStanding] = [:]) { set(ids, others) }
        func set(_ ids: Set<Int64>?, _ others: [Int64: WatchmanTrayStanding] = [:]) {
            lock.withLock {
                standings = ids.map { ids in
                    others.merging(ids.map { ($0, .ready(mergesMain: false)) }) { other, _ in other }
                }
            }
        }
        func read() throws -> [Int64: WatchmanTrayStanding] {
            struct Locked: LocalizedError { var errorDescription: String? { "locked" } }
            guard let standings = lock.withLock({ standings }) else { throw Locked() }
            return standings
        }
    }

    private func tray(_ runner: Runner, _ goals: Goals) -> WatchmanCenter {
        let center = held(runner)
        center.readTrayStandings = { try goals.read() }
        return center
    }

    private func trayView(_ center: WatchmanCenter) throws -> WatchmanArmSheet {
        WatchmanArmSheet(content: try XCTUnwrap(center.sheet?.content), onCancel: {}, onConfirm: { _ in })
    }

    nonisolated private static func check(only: String? = nil) -> [String] {
        ["watchman", "arm", "--all-running"] + (only.map { ["--only", $0] } ?? []) + ["--check", "--json"]
    }

    private static func armAll(_ only: String) -> [String] { ["watchman", "arm", "--all-running", "--only", only, "--json"] }

    func testTrayWithEveryGoal() async throws {
        let runner = Runner()
        runner.reply("check", #"{"ok":true,"first_time":false,"sessions":[5,6]}"#)
        let center = tray(runner, Goals([5, 6, 7]))
        _ = await center.handAllRunning()
        XCTAssertEqual(center.sheet?.sessions, [5, 6])
        XCTAssertEqual(center.sheet?.content.leftOut, WatchmanLeftOut())
        XCTAssertEqual(runner.args("check"), [Self.check()])
        await center.confirmShown()
        XCTAssertEqual(runner.args("arm"), [Self.armAll("5,6")])
    }

    func testTrayLeavesOutSessionsWithoutAGoal() async throws {
        let runner = Runner()
        runner.reply("check", #"{"ok":true,"first_time":false,"sessions":[5,6,7]}"#)
        // The second check asks about the sessions with a goal only.
        let second = { runner.reply("check", #"{"ok":true,"first_time":false,"sessions":[6]}"#) }
        let center = tray(runner, Goals([6]))
        runner.on("check") { if runner.args("check").last == Self.check(only: "6") { second() } }
        _ = await center.handAllRunning()
        XCTAssertEqual(runner.args("check"), [Self.check(), Self.check(only: "6")])
        XCTAssertEqual(center.sheet?.sessions, [6])
        XCTAssertEqual(center.sheet?.content.leftOut, WatchmanLeftOut(noGoal: 2))
        XCTAssertNoThrow(try trayView(center).inspect().find(text: Copy.leftOutLine(2)))
        XCTAssertNoThrow(try trayView(center).inspect().find(button: "Hand over"))
        await center.confirmShown()
        XCTAssertNil(center.sheet)
        XCTAssertEqual(runner.args("arm"), [Self.armAll("6")])
    }

    func testTrayWithNoGoalOnlySaysSo() async throws {
        let runner = Runner()
        runner.reply("check", #"{"ok":true,"first_time":true,"sessions":[5]}"#)
        let goals = Goals([])
        let center = tray(runner, goals)
        let opened = await center.handAllRunning()
        XCTAssertTrue(opened)
        let view = try trayView(center)
        XCTAssertNoThrow(try view.inspect().find(text: Copy.leftOutLine(1)))
        XCTAssertThrowsError(try view.inspect().find(button: "Hand over"))
        XCTAssertThrowsError(try view.inspect().find(ViewType.TextField.self))
        XCTAssertEqual(center.sheet?.content.lines, [])
        // Even a confirm that gets through runs nothing.
        await center.confirmShown()
        XCTAssertEqual(runner.args("check").count, 1)
        XCTAssertEqual(runner.args("arm"), [])
        center.sheet = nil

        // A failed read is never "no goal".
        goals.set(nil)
        _ = await center.handAllRunning()
        XCTAssertNil(center.sheet)
        XCTAssertEqual(center.armNotices[.allRunning], Copy.armFailed("Could not read the goal: locked"))
        XCTAssertEqual(runner.args("arm"), [])
    }

    /// A goal removed while the sheet is open: the new set is shown and
    /// confirmed again. Removed after that read: Go refuses, the sheet stays.
    func testTrayGoalRemovedBeforeConfirm() async throws {
        let runner = Runner()
        runner.reply("check", #"{"ok":true,"first_time":false,"sessions":[5,6]}"#)
        let goals = Goals([5, 6])
        let center = tray(runner, goals)
        _ = await center.handAllRunning()
        goals.set([6])
        runner.on("check") {
            let only = runner.args("check").last == Self.check(only: "6")
            runner.reply("check", #"{"ok":true,"first_time":false,"sessions":\#(only ? "[6]" : "[5,6]")}"#)
        }
        await center.confirmShown("finish")
        XCTAssertEqual(runner.args("arm"), [])
        XCTAssertEqual(center.sheet?.sessions, [6])
        XCTAssertEqual(center.sheet?.content.leftOut, WatchmanLeftOut(noGoal: 1))
        XCTAssertEqual(center.sheet?.content.notice, Copy.sessionsChanged)
        XCTAssertEqual(center.sheet?.instruction, "finish")

        runner.reply("arm", #"{"ok":false,"error":"no goal; sessions without one: 6"}"#, exitCode: 1)
        await center.confirmShown("finish")
        XCTAssertEqual(center.sheetError, "Could not save: no goal; sessions without one: 6")
        goals.set([])
        await center.confirmShown("finish")
        XCTAssertEqual(center.sheet?.sessions, [])
        XCTAssertEqual(center.sheet?.content.leftOut, WatchmanLeftOut(noGoal: 2))
        XCTAssertEqual(runner.args("arm").count, 1)
    }

    /// Who merges was never chosen on 5's project: left out with its own
    /// reason at open, and 6 at the confirm's recheck. 8 is Watchman's
    /// already: neither handed over nor counted.
    func testTrayLeavesOutProjectsWithoutAMergingChoice() async throws {
        let runner = Runner()
        runner.on("check") {
            let args = runner.args("check").last ?? []
            let only = args.firstIndex(of: "--only").map { args[$0 + 1] }
            runner.reply("check", #"{"ok":true,"first_time":false,"sessions":[\#(only ?? "4,5,6,7,8")]}"#)
        }
        let goals = Goals([6, 7], [5: .mergingUnset, 8: .held])
        let center = tray(runner, goals)
        _ = await center.handAllRunning()
        XCTAssertEqual(center.sheet?.sessions, [6, 7])
        XCTAssertEqual(center.sheet?.content.leftOut, WatchmanLeftOut(noGoal: 1, mergingUnset: 1))
        XCTAssertNoThrow(try trayView(center).inspect().find(text: Copy.leftOutLine(1)))
        XCTAssertNoThrow(try trayView(center).inspect().find(text: Copy.leftOutMergingLine(1)))

        goals.set([7], [5: .mergingUnset, 6: .mergingUnset, 8: .held])
        await center.confirmShown()
        XCTAssertEqual(runner.args("arm"), [])
        XCTAssertEqual(center.sheet?.sessions, [7])
        XCTAssertEqual(center.sheet?.content.leftOut, WatchmanLeftOut(noGoal: 1, mergingUnset: 2))
        await center.confirmShown()
        XCTAssertEqual(runner.args("arm"), [Self.armAll("7")])

        goals.set([], [4: .held, 5: .mergingUnset, 6: .held, 7: .held, 8: .held])
        _ = await center.handAllRunning()
        XCTAssertEqual(center.sheet?.content.leftOut, WatchmanLeftOut(mergingUnset: 1))
        XCTAssertThrowsError(try trayView(center).inspect().find(button: "Hand over"))
        center.sheet = nil

        goals.set([], [4: .held, 5: .held, 6: .held, 7: .held, 8: .held])
        let opened = await center.handAllRunning()
        XCTAssertFalse(opened)
        XCTAssertEqual(center.armNotices[.allRunning], Copy.allHeld)
    }

    /// One project where Watchman merges into main is enough for the tray
    /// not to promise the owner that merge.
    func testTrayLimitsLine() async throws {
        let runner = Runner()
        runner.reply("check", #"{"ok":true,"first_time":true,"sessions":[5,6]}"#)
        for (others, line) in [([:], Copy.limitsLine), ([6: .ready(mergesMain: true)], Copy.limitsLineMergesMain)]
            as [([Int64: WatchmanTrayStanding], String)] {
            let center = tray(runner, Goals([5, 6], others))
            _ = await center.handAllRunning()
            XCTAssertNoThrow(try trayView(center).inspect().find(text: line))
        }
    }

    /// Watchman came to merge into main on a listed project after the sheet
    /// opened: the sheet says so with the new line, and nothing is armed.
    func testTrayConfirmSeesMergingIntoMain() async throws {
        let runner = Runner()
        runner.reply("check", #"{"ok":true,"first_time":true,"sessions":[5,6]}"#)
        let goals = Goals([5, 6])
        let center = tray(runner, goals)
        _ = await center.handAllRunning()
        XCTAssertNoThrow(try trayView(center).inspect().find(text: Copy.limitsLine))
        goals.set([5, 6], [6: .ready(mergesMain: true)])
        await center.confirmShown()
        XCTAssertEqual(runner.args("arm"), [])
        XCTAssertEqual(center.sheet?.content.notice, Copy.mergingChanged)
        XCTAssertNoThrow(try trayView(center).inspect().find(text: Copy.limitsLineMergesMain))
        await center.confirmShown()
        XCTAssertEqual(runner.args("arm").count, 1)
    }

    // MARK: - The database

    func testTrayStandings() async throws {
        let (pool, path) = try TestDatabase.createPool()
        addTeardownBlock { TestDatabase.cleanup(path: path) }
        try await pool.write { db in
            func session(_ project: Int64, _ target: Int64?) throws -> Int64 {
                let id = try TerminalSessionQueries.create(db, .init(
                    projectID: project, kind: .claude, title: "one", folderPath: "/tmp/acme",
                    agentSessionID: UUID().uuidString.lowercased())).id
                try TestDatabase.setSessionTarget(db, session: id, target: target)
                return id
            }
            // Who approves: all three stored, two, or none.
            for (index, (value, reviews, want)) in [
                ("all", 3, .ready(mergesMain: true)), ("off", 3, .ready(mergesMain: false)),
                ("umbrella", 3, .ready(mergesMain: false)), ("??", 3, .mergingUnset), (nil, 3, .mergingUnset),
                ("umbrella", 2, .reviewsUnset), ("off", 0, .reviewsUnset), (nil, 0, .mergingUnset)
            ].enumerated() as EnumeratedSequence<[(String?, Int, WatchmanTrayStanding)]> {
                let project = try TestDatabase.insertWorkbench(db, folder: "/tmp/acme-\(index)")
                if let value {
                    try db.execute(sql: """
                        INSERT INTO watchman_project_settings (workbench_id, key, value, updated_at)
                        VALUES (?, 'auto_merge', ?, '2026-12-09T02:00:00Z')
                        """, arguments: [project, value])
                }
                for doc in WatchmanReviewDoc.allCases.prefix(reviews) {
                    try db.execute(sql: """
                        INSERT INTO watchman_project_settings (workbench_id, key, value, updated_at)
                        VALUES (?, ?, 'me', '2026-12-09T02:00:00Z')
                        """, arguments: [project, doc.key])
                }
                let with = try TestDatabase.insertWorkbenchTarget(db, projectID: project, text: "With")
                let without = try TestDatabase.insertWorkbenchTarget(db, projectID: project, text: "Without", parentID: with)
                try TestDatabase.insertWatchmanGoal(db, target: with, verdicts: ["open"])
                let (ready, bare, own) = try (session(project, with), session(project, without), session(project, nil))
                try TestDatabase.armWatchman(db, "session", own)
                var standings = try WatchmanGoalQueries.trayStandings(db)
                XCTAssertEqual(standings[ready], want)
                XCTAssertEqual(standings[bare], .noGoal, "a parent's goal does not count")
                XCTAssertEqual(standings[own], .held)
                let deleted = try session(project, with)
                try db.execute(sql: "UPDATE terminal_sessions SET delete_requested_at = '2026-12-09T02:00:00Z' WHERE id = ?",
                               arguments: [deleted])
                XCTAssertNil(try WatchmanGoalQueries.trayStandings(db)[deleted])
                // Both under an armed target now.
                try TestDatabase.armWatchman(db, "target", with)
                standings = try WatchmanGoalQueries.trayStandings(db)
                XCTAssertEqual(standings[bare], .held)
                XCTAssertEqual(standings[ready], [.mergingUnset, .reviewsUnset].contains(want) ? .held : want)
            }
        }
    }

    func testTargetSnapshot() async throws {
        let (pool, path) = try TestDatabase.createPool()
        addTeardownBlock { TestDatabase.cleanup(path: path) }
        try await pool.write { db in
            let project = try TestDatabase.insertWorkbench(db, folder: "/tmp/acme")
            let with = try TestDatabase.insertWorkbenchTarget(db, projectID: project, text: "With")
            let without = try TestDatabase.insertWorkbenchTarget(db, projectID: project, text: "Without", parentID: with)
            try TestDatabase.insertWatchmanGoal(db, target: with, verdicts: ["open"])
            try TestDatabase.armWatchman(db, "target", with)
            let read = try XCTUnwrap(WatchmanGoalQueries.snapshot(db, scope: .target(with), shown: false))
            XCTAssertEqual(read, WatchmanGoalSnapshot(
                scope: .target(with), workbenchID: project, sessionTarget: with, text: "With", goal: "Ship it",
                criteria: ["Criterion 0"], revision: read.revision, ownRow: true, workbenchName: "acme"))
            XCTAssertGreaterThan(read.revision, 0)
            let bare = try WatchmanGoalQueries.snapshot(db, scope: .target(without), shown: false)
            XCTAssertNil(bare?.goal)
            XCTAssertEqual(bare?.revision, 0)
            XCTAssertNil(try WatchmanGoalQueries.snapshot(db, scope: .target(999), shown: false))
        }
    }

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
                agentSessionID: UUID().uuidString.lowercased())).id
            return (project, parent, child, session)
        }
        func read(shown: Bool) async throws -> WatchmanGoalSnapshot? {
            try await pool.read { try WatchmanGoalQueries.snapshot($0, scope: .session(ids.session), shown: shown) }
        }
        var now = try await read(shown: false)
        XCTAssertEqual(now, WatchmanGoalSnapshot(scope: .session(ids.session), workbenchID: ids.project, text: "one",
                                                 workbenchName: "acme"))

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
        let center = held(runner)
        center.readGoalSnapshot = { scope, shown in
            try await pool.read { try WatchmanGoalQueries.snapshot($0, scope: scope, shown: shown) }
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

    // MARK: - Who approves

    private typealias SetupFixtures = WatchmanSetupFixtures

    /// The project chose who merges; `stored` are its approvers.
    nonisolated private static func approvers(_ stored: [WatchmanReviewDoc: WatchmanReviewer]) -> String {
        WatchmanSetupFixtures.settings(autoMerge: "umbrella", source: "project", reviews: stored)
    }

    private func sheetView(_ center: WatchmanCenter, onRetry: @escaping () -> Void = {}) throws -> WatchmanArmSheet {
        let sheet = try XCTUnwrap(center.sheet)
        return WatchmanArmSheet(content: sheet.content, error: center.sheetError, goal: sheet.goal, onRetryReviews: onRetry,
                                onProjectSettings: { _ in }, onCancel: {}, onConfirm: { _ in })
    }

    private func sentReviews(_ runner: Runner) throws -> [String: String]? {
        try runner.sent("arm")["reviews"] as? [String: String]
    }

    func testReviewRowsFirstHandOver() async throws {
        let runner = Runner()
        runner.reply("settings", Self.approvers([:]))
        let center = center(runner, Store(Self.stored))
        let model = try await opened(center)
        XCTAssertEqual(model.reviews, .ask(missing: [.design, .spec, .plan], hint: SetupFixtures.reviewLastHint))
        XCTAssertEqual(model.reviewPicks, SetupFixtures.mockupReviews, "the pre-fill")
        XCTAssertNoThrow(try sheetView(center).inspect().find(text: Copy.reviewsQuestion))
        XCTAssertNoThrow(try sheetView(center).inspect().find(text: SetupFixtures.reviewLastHint))
        XCTAssertNoThrow(try sheetView(center).inspect().find(text: "how it is split into tasks"))
        model.pickReview(.plan, .me)
        await center.confirmShown()
        XCTAssertNil(center.sheet)
        XCTAssertEqual(try sentReviews(runner), ["design": "me", "spec": "me", "plan": "me"])
    }

    func testReviewRowsOnlyUnset() async throws {
        let runner = Runner()
        runner.reply("settings", Self.approvers([.design: .watchman]))
        let center = center(runner, Store(Self.stored))
        let model = try await opened(center)
        XCTAssertEqual(model.reviews, .ask(missing: [.spec, .plan], hint: SetupFixtures.reviewLastHint))
        XCTAssertNoThrow(try sheetView(center).inspect().find(text: "what gets built"))
        XCTAssertThrowsError(try sheetView(center).inspect().find(text: "mockups and layouts"))
        await center.confirmShown()
        XCTAssertEqual(try sentReviews(runner), ["spec": "me", "plan": "watchman"])
    }

    func testReviewRowsLaterShowOneLine() async throws {
        let runner = Runner()
        runner.reply("settings", Self.approvers(SetupFixtures.mockupReviews))
        let center = center(runner, Store(Self.stored))
        let model = try await opened(center)
        XCTAssertEqual(model.reviews, .fixed(SetupFixtures.mockupReviews))
        let view = try sheetView(center)
        XCTAssertNoThrow(try view.inspect().find(text: WatchmanSetupCopy.approvalsLine(SetupFixtures.mockupReviews)))
        XCTAssertNoThrow(try view.inspect().find(text: Copy.projectSettings))
        XCTAssertThrowsError(try view.inspect().find(text: Copy.reviewsQuestion))
        await center.confirmShown()
        XCTAssertNil(center.sheet)
        XCTAssertNil(try runner.sent("arm")["reviews"])
    }

    func testReviewRowsUnreadBlocksHandOver() async throws {
        let runner = Runner()
        runner.reply("settings", "", exitCode: 1, stderr: "error: locked")
        let center = center(runner, Store(Self.stored))
        let model = try await opened(center)
        let token = try XCTUnwrap(center.sheet?.token)
        XCTAssertEqual(model.reviews, .unread("error: locked"))
        XCTAssertFalse(model.canSave)
        var retries = 0
        let view = try sheetView(center) { retries += 1 }
        XCTAssertNoThrow(try view.inspect().find(text: Copy.reviewsUnread("error: locked")))
        try view.inspect().find(button: Copy.retry).tap()
        XCTAssertEqual(retries, 1)
        await center.confirmShown()
        XCTAssertEqual(runner.args("arm"), [])
        XCTAssertEqual(runner.args("merge"), [])

        runner.reply("settings", Self.approvers([:]))
        await center.retryReviews(token: token)
        XCTAssertEqual(model.reviews, .ask(missing: [.design, .spec, .plan], hint: SetupFixtures.reviewLastHint))
        XCTAssertEqual(model.merging, .fixed(.umbrella), "the same read: who merges is shown again too")
        XCTAssertTrue(model.canSave)
        await center.confirmShown()
        XCTAssertEqual(try sentReviews(runner), ["design": "me", "spec": "me", "plan": "watchman"])
    }

    /// Go refuses the picks: another value was stored meanwhile. Reload shows
    /// it and keeps what the owner typed.
    func testReviewRowsSetElsewhere() async throws {
        let runner = Runner()
        runner.reply("settings", Self.approvers([:]))
        runner.reply("arm", #"{"ok":false,"error":"Who approves was set elsewhere. Check it, then hand over again"}"#,
                     exitCode: 1)
        let center = center(runner, Store(Self.stored))
        let model = try await opened(center)
        let token = try XCTUnwrap(center.sheet?.token)
        model.goal = "Typed"
        try add("Docs", to: model)
        await center.confirmShown()
        XCTAssertEqual(center.sheetError, Copy.reviewsSetElsewhere)
        XCTAssertFalse(model.canSave)
        XCTAssertTrue(model.canReload)
        XCTAssertNoThrow(try sheetView(center).inspect().find(button: Copy.reload))

        runner.reply("settings", Self.approvers(SetupFixtures.allWatchman))
        await center.reloadSheet(token: token)
        XCTAssertNil(center.sheetError)
        XCTAssertEqual(model.reviews, .fixed(SetupFixtures.allWatchman))
        XCTAssertEqual(model.goal, "Typed")
        XCTAssertEqual(texts(model), ["Tests pass", "Docs"])
        runner.reply("arm", #"{"ok":true}"#)
        await center.confirmShown("Prefer small PRs")
        XCTAssertNil(center.sheet)
        let sent = try runner.sent("arm")
        XCTAssertNil(sent["reviews"])
        XCTAssertEqual(sent["goal"] as? String, "Typed")
    }

    /// The line said all three were stored; Go found one unset meanwhile.
    func testReviewRowsUnsetMeanwhile() async throws {
        let runner = Runner()
        runner.reply("settings", Self.approvers(SetupFixtures.allWatchman))
        runner.reply("arm", #"{"ok":false,"error":"Choose who approves the design, the spec and the plan first"}"#,
                     exitCode: 1)
        let center = center(runner, Store(Self.stored))
        let model = try await opened(center)
        let token = try XCTUnwrap(center.sheet?.token)
        model.goal = "Typed"
        await center.confirmShown()
        XCTAssertEqual(center.sheetError, Copy.reviewsToChoose)
        XCTAssertFalse(model.canSave)

        runner.reply("settings", Self.approvers([.design: .me]))
        await center.reloadSheet(token: token)
        XCTAssertEqual(model.reviews, .ask(missing: [.spec, .plan], hint: SetupFixtures.reviewLastHint))
        XCTAssertEqual(model.goal, "Typed")
        runner.reply("arm", #"{"ok":true}"#)
        await center.confirmShown()
        XCTAssertEqual(try sentReviews(runner), ["spec": "me", "plan": "watchman"])
    }

    /// The line said who merges; Go found the project's choice removed
    /// meanwhile (ErrAutoMergeUnset): the sheet asks with the shown choice
    /// picked, keeps the text, and the next confirm sends the pick.
    func testMergeChoiceUnsetMeanwhile() async throws {
        let runner = Runner()
        runner.reply("settings", Self.approvers(SetupFixtures.allWatchman))
        runner.reply("arm", #"{"ok":false,"error":"Choose who merges first"}"#, exitCode: 1)
        let center = center(runner, Store(Self.stored))
        let model = try await opened(center)
        XCTAssertEqual(model.merging, .fixed(.umbrella))
        model.goal = "Typed"
        await center.confirmShown()
        XCTAssertEqual(center.sheetError, Copy.mergingToChoose)
        XCTAssertEqual(model.merging, .ask)
        XCTAssertEqual(model.mergePick, .umbrella)
        XCTAssertEqual(model.goal, "Typed")

        runner.reply("settings", WatchmanSetupFixtures.settings(autoMerge: "all", source: "default",
                                                                reviews: SetupFixtures.allWatchman))
        runner.reply("arm", #"{"ok":true}"#)
        await center.confirmShown()
        XCTAssertNil(center.sheet)
        let sent = try runner.sent("arm")
        XCTAssertEqual(sent["auto_merge"] as? String, "umbrella")
        XCTAssertEqual(sent["goal"] as? String, "Typed")
    }

    func testGoalEditOfArmedSessionAsksNoReviews() async throws {
        let runner = Runner()
        runner.reply("settings", Self.approvers([:]))
        let center = center(runner, Store(Self.goal("Ship it", ["Tests pass"], revision: 3, ownRow: true)))
        await center.editGoal(sessionID: 5, title: "Export settings")
        let model = try XCTUnwrap(center.sheet?.goal)
        XCTAssertEqual(model.reviews, .none)
        XCTAssertThrowsError(try sheetView(center).inspect().find(text: Copy.reviewsQuestion))
        try add("Docs", to: model)
        await center.confirmShown()
        XCTAssertNil(center.sheet)
        XCTAssertEqual(runner.args("set").count, 1)
        XCTAssertEqual(runner.args("merge"), [])
        XCTAssertEqual(runner.args("arm"), [])
    }

    /// Editing a session handed over before goals: who merges was not read,
    /// and the confirm's read finds it unset, so the sheet asks and arms
    /// nothing. Who approves is not asked while editing.
    func testGoalEditUnreadMergingAsks() async throws {
        let runner = Runner()
        runner.reply("settings", "", exitCode: 1, stderr: "error: locked")
        let snapshot = WatchmanGoalSnapshot(scope: .session(5), workbenchID: 1, sessionTarget: 9, text: "Export settings",
                                            ownRow: true)
        let center = center(runner, Store(snapshot))
        await center.editGoal(sessionID: 5, title: "Export settings")
        let model = try XCTUnwrap(center.sheet?.goal)
        await model.draftTask?.value
        XCTAssertEqual(model.save, .handOver)
        XCTAssertEqual(model.merging, .unread("error: locked"))
        XCTAssertEqual(model.reviews, .none)
        model.goal = "Typed"
        runner.reply("settings", WatchmanSetupFixtures.settings(autoMerge: "off", source: "default"))
        await center.confirmShown()
        XCTAssertEqual(center.sheetError, Copy.mergingToChoose)
        XCTAssertEqual(model.merging, .ask)
        XCTAssertEqual(runner.args("arm"), [])
        XCTAssertEqual(runner.args("merge"), [])
    }

    /// A target stores the choices in one call before the arm; a failed arm
    /// retries alone, and a value kept elsewhere stops before the arm.
    func testTargetRetryAfterReviews() async throws {
        let runner = Runner()
        let unset = WatchmanSetupFixtures.settings(autoMerge: "off", source: "default", reviews: [:])
        runner.reply("settings", unset)
        runner.reply("merge", #"{"stored":["auto_merge","review_design","review_spec","review_plan"]}"#)
        runner.on("merge") {
            runner.reply("settings", WatchmanSetupFixtures.settings(
                autoMerge: "all", source: "project", reviews: SetupFixtures.mockupReviews))
        }
        runner.reply("arm", #"{"ok":false,"error":"database is locked"}"#, exitCode: 1)
        let first = center(runner, Store(Self.target("Ship it", ["Tests pass"], revision: 3)))
        let model = try await openedTarget(first)
        XCTAssertEqual(model.reviews, .ask(missing: [.design, .spec, .plan], hint: SetupFixtures.reviewLastHint))
        model.mergePick = .all
        await first.confirmShown()
        XCTAssertEqual(runner.args("merge"), [[
            "watchman", "settings", "set", "--workbench", "1", "--set", "auto_merge=all", "--set", "review_design=me",
            "--set", "review_spec=me", "--set", "review_plan=watchman", "--if-unset", "--json"
        ]])
        XCTAssertEqual(runner.args("arm"), [Self.armTarget])
        XCTAssertEqual(model.reviews, .fixed(SetupFixtures.mockupReviews))
        runner.reply("arm", #"{"ok":true}"#)
        await first.confirmShown()
        XCTAssertNil(first.sheet)
        XCTAssertEqual(runner.args("merge").count, 1, "Retry runs the arm alone")
        XCTAssertEqual(runner.args("arm").count, 2)

        // Kept: the plan was stored elsewhere as the owner's.
        let other = Runner()
        let theirs: [WatchmanReviewDoc: WatchmanReviewer] = [.design: .me, .spec: .me, .plan: .me]
        other.reply("settings", unset)
        other.reply("merge", #"{"stored":["auto_merge","review_design","review_spec"],"kept":{"review_plan":"me"}}"#)
        other.on("merge") {
            other.reply("settings", WatchmanSetupFixtures.settings(autoMerge: "all", source: "project", reviews: theirs))
        }
        let second = center(other, Store(Self.target("Ship it", ["Tests pass"], revision: 3)))
        let picked = try await openedTarget(second)
        picked.mergePick = .all
        await second.confirmShown()
        XCTAssertEqual(other.args("arm"), [])
        XCTAssertEqual(second.sheetError, "Who approves was set elsewhere. Check it, then hand over again.")
        XCTAssertEqual(picked.reviews, .fixed(theirs))
        await second.confirmShown()
        XCTAssertNil(second.sheet)
        XCTAssertEqual(other.args("arm"), [Self.armTarget])
        XCTAssertEqual(other.args("merge").count, 1)
    }

    /// `settings set` exited 0, its reply unreadable: the sheet says so (showing what is stored), arms nothing.
    func testUnreadableSettingsReplyIsNotTakenForStored() async throws {
        let runner = Runner()
        runner.reply("settings", WatchmanSetupFixtures.settings(autoMerge: "off", source: "default", reviews: [:]))
        runner.reply("merge", "not json")
        runner.on("merge") {
            runner.reply("settings", WatchmanSetupFixtures.settings(
                autoMerge: "all", source: "project", reviews: SetupFixtures.mockupReviews))
        }
        let center = center(runner, Store(Self.target("Ship it", ["Tests pass"], revision: 3)))
        let model = try await openedTarget(center)
        model.mergePick = .all
        await center.confirmShown()
        XCTAssertEqual(runner.args("arm"), [])
        XCTAssertEqual(center.sheetError, Copy.saveFailed(Copy.replyUnreadable))
        XCTAssertEqual(model.reviews, .fixed(SetupFixtures.mockupReviews), "what is stored now is shown")
    }

    /// Go found who approves unset because a workbench merge moved the target
    /// to another project meanwhile: Reload reads that project, and the
    /// approvers picked then are stored there, not on the project gone.
    func testTargetReloadAfterWorkbenchMerge() async throws {
        let runner = Runner()
        runner.reply("check", #"{"ok":true,"first_time":true,"protection_warning":"acme-web: main is not protected"}"#)
        runner.reply("settings", WatchmanSetupFixtures.settings(autoMerge: "off", source: "default", reviews: [:]))
        runner.reply("merge", #"{"stored":["auto_merge","review_design","review_spec","review_plan"]}"#)
        runner.on("merge") {
            runner.reply("settings", WatchmanSetupFixtures.settings(
                autoMerge: "all", source: "project", reviews: SetupFixtures.mockupReviews))
        }
        runner.reply("arm", #"{"ok":false,"error":"Choose who approves the design, the spec and the plan first"}"#,
                     exitCode: 1)
        let store = Store(Self.target("Ship it", ["Tests pass"], revision: 3))
        let center = center(runner, store)
        let model = try await openedTarget(center)
        let token = try XCTUnwrap(center.sheet?.token)
        XCTAssertEqual(center.sheet?.content.title, Copy.sheetTitle("acme-web"))
        model.mergePick = .all
        model.pickReview(.plan, .watchman)
        model.goal = "Ship it today"
        runner.reply("set", #"{"ok":true}"#)
        store.set(Self.target("Ship it today", ["Tests pass"], revision: 4))
        await center.confirmShown()
        XCTAssertEqual(center.sheetError, Copy.reviewsToChoose)

        // Merged into acme-api, which has no approvers and other warnings.
        store.set(WatchmanGoalSnapshot(scope: .target(9), workbenchID: 2, sessionTarget: 9, text: "Export settings",
                                       goal: "Ship it today", criteria: ["Tests pass"], revision: 4,
                                       workbenchName: "acme-api"))
        runner.reply("settings", WatchmanSetupFixtures.settings(
            workbench: 2, autoMerge: "all", source: "project", reviews: [:],
            reviewPreFill: [.design: .me, .spec: .me, .plan: .me]))
        runner.reply("check", #"{"ok":true,"first_time":true,"protection_warning":"acme-api: main is not protected"}"#)
        await center.reloadSheet(token: token)
        XCTAssertNil(center.sheetError)
        XCTAssertEqual(model.snapshot.workbenchID, 2)
        XCTAssertEqual(model.goal, "Ship it today")
        XCTAssertEqual(model.merging, .fixed(.all))
        XCTAssertEqual(model.reviewPick(.plan), .me, "a pick made for the project gone does not carry over")
        XCTAssertEqual(runner.args("check").count, 2)
        XCTAssertEqual(center.sheet?.token, token)
        XCTAssertEqual(center.sheet?.content.title, Copy.sheetTitle("acme-api"))
        XCTAssertEqual(center.sheet?.content.warnings, ["acme-api: main is not protected"])

        runner.reply("merge", #"{"stored":["review_design","review_spec","review_plan"]}"#)
        runner.on("merge") {
            runner.reply("settings", WatchmanSetupFixtures.settings(
                workbench: 2, autoMerge: "all", source: "project", reviews: [.design: .me, .spec: .me, .plan: .me]))
        }
        runner.reply("arm", #"{"ok":true}"#)
        await center.confirmShown()
        XCTAssertNil(center.sheetError)
        XCTAssertNil(center.sheet)
        XCTAssertEqual(runner.args("merge").last, [
            "watchman", "settings", "set", "--workbench", "2", "--set", "review_design=me", "--set", "review_spec=me",
            "--set", "review_plan=me", "--if-unset", "--json"
        ])
    }

    /// The session in workbench 2 after a merge, as `Self.goal` but moved.
    nonisolated private static func moved(
        _ goal: String = "Ship it", _ criteria: [String] = ["Tests pass"], revision: Int = 3, ownRow: Bool = false
    ) -> WatchmanGoalSnapshot {
        WatchmanGoalSnapshot(scope: .session(5), workbenchID: 2, sessionTarget: 9, text: "Export settings", goal: goal,
                             criteria: criteria, revision: revision, ownRow: ownRow, workbenchName: "acme-api")
    }

    /// A session's hand-over refused for who approves, Reload pending.
    private func refusedForReviews(_ runner: Runner, _ store: Store) async throws -> (WatchmanCenter, UUID) {
        runner.reply("settings", Self.approvers([:]))
        runner.reply("arm", #"{"ok":false,"error":"Who approves was set elsewhere. Check it, then hand over again"}"#,
                     exitCode: 1)
        let center = center(runner, store)
        _ = try await opened(center)
        let token = try XCTUnwrap(center.sheet?.token)
        await center.confirmShown()
        XCTAssertEqual(center.sheetError, Copy.reviewsSetElsewhere)
        return (center, token)
    }

    /// The goal editor stays one after a merge: Reload runs no arm check and
    /// Save writes the goal alone.
    func testGoalEditReloadAfterMergeStaysAGoalEdit() async throws {
        let runner = Runner()
        let store = Store(Self.goal("Ship it", ["Tests pass"], revision: 3, ownRow: true))
        let center = center(runner, store)
        await center.editGoal(sessionID: 5, title: "Export settings")
        let sheet = try XCTUnwrap(center.sheet)
        let model = try XCTUnwrap(sheet.goal)
        try add("Docs", to: model)
        store.set(Self.goal("Other", ["x"], revision: 3, target: 12))
        await center.confirmShown()
        XCTAssertEqual(center.sheetError, Copy.changedElsewhere)

        store.set(Self.moved(revision: 4, ownRow: true))
        await center.reloadSheet(token: sheet.token)
        XCTAssertEqual(center.sheet?.content.title, "Goal and criteria")
        XCTAssertEqual(runner.args("check"), [])
        try add("Docs", to: model)
        await center.confirmShown()
        XCTAssertNil(center.sheet)
        XCTAssertEqual(runner.args("set").count, 1)
        XCTAssertEqual(runner.args("arm"), [])
    }

    /// A directly armed session with no goal, its goal editor's hand-over
    /// refused because the session moved: the sheet waits for Reload.
    private func refusedGoalHandOver(
        _ runner: Runner, _ store: Store
    ) async throws -> (WatchmanCenter, WatchmanArmSheetRequest, WatchmanArmSheetModel) {
        runner.reply("settings", Self.approvers([:]))
        let center = center(runner, store)
        await center.editGoal(sessionID: 5, title: "Export settings")
        let sheet = try XCTUnwrap(center.sheet)
        let model = try XCTUnwrap(sheet.goal)
        XCTAssertEqual(model.save, .handOver)
        model.goal = "Ship it"
        try add("Tests pass", to: model)
        XCTAssertTrue(model.canSave)
        runner.reply("arm", #"{"ok":false,"error":"Changed elsewhere — reload"}"#, exitCode: 1)
        await center.confirmShown()
        XCTAssertEqual(center.sheetError, Copy.changedElsewhere)
        return (center, sheet, model)
    }

    /// A session with no goal, in workbench `workbench`.
    nonisolated private static func noGoal(_ workbench: Int64, _ name: String? = nil) -> WatchmanGoalSnapshot {
        WatchmanGoalSnapshot(scope: .session(5), workbenchID: workbench, sessionTarget: 9, text: "Export settings",
                             goal: nil, criteria: [], revision: 0, ownRow: true, workbenchName: name)
    }

    /// A directly armed session with no goal: its goal editor's Save hands
    /// over. After a merge Reload runs the new project's arm check and shows
    /// its disclosures and warnings in the goal editor, which stays one.
    func testGoalHandOverReloadAfterMergeChecksTheNewProject() async throws {
        let runner = Runner()
        let store = Store(Self.noGoal(1))
        let (center, sheet, model) = try await refusedGoalHandOver(runner, store)

        store.set(Self.noGoal(2, "acme-api"))
        runner.reply("settings", WatchmanSetupFixtures.settings(
            workbench: 2, autoMerge: "all", source: "project", reviews: SetupFixtures.allWatchman))
        runner.reply("check", #"{"ok":true,"first_time":true,"protection_warning":"acme-api: main is not protected"}"#)
        await center.reloadSheet(token: sheet.token)
        XCTAssertNil(center.sheetError)
        XCTAssertEqual(runner.args("check").count, 1)
        XCTAssertEqual(center.sheet?.token, sheet.token, "the editor stays open")
        let content = try XCTUnwrap(center.sheet?.content)
        XCTAssertEqual(content.mode, .goal)
        XCTAssertEqual(content.title, "Goal and criteria")
        XCTAssertEqual(content.subject, sheet.content.subject)
        XCTAssertEqual(content.warnings, ["acme-api: main is not protected"])
        XCTAssertEqual(content.body, Copy.sheetBody)
        XCTAssertTrue(content.lines.contains { $0.text == Copy.analyticsLine })
        XCTAssertEqual(model.goal, "Ship it")
        XCTAssertTrue(model.canSave)

        runner.reply("arm", #"{"ok":true}"#)
        await center.confirmShown()
        XCTAssertNil(center.sheet)
        XCTAssertEqual(runner.args("set"), [])
        XCTAssertEqual(runner.args("arm").last?.contains("--hand-over-file"), true)
    }

    /// A failed check after a merge, then a goal saved elsewhere: the editor
    /// now saves the goal alone, so nothing blocks it and no arming lines
    /// stay from an earlier check.
    func testGoalSavedElsewhereAfterFailedRecheckSavesTheGoal() async throws {
        let runner = Runner()
        let store = Store(Self.noGoal(1))
        let (center, sheet, model) = try await refusedGoalHandOver(runner, store)
        store.set(Self.noGoal(2, "acme-api"))
        runner.reply("settings", Self.approvers(SetupFixtures.allWatchman))
        runner.reply("check", #"{"ok":true,"first_time":true,"protection_warning":"acme-api: main is not protected"}"#)
        await center.reloadSheet(token: sheet.token)
        XCTAssertFalse(try XCTUnwrap(center.sheet?.content.lines).isEmpty)

        store.set(Self.noGoal(3, "acme-ops"))
        runner.reply("check", "", exitCode: 1, stderr: "error: locked")
        await center.reloadSheet(token: sheet.token)
        XCTAssertFalse(model.canSave)

        store.set(WatchmanGoalSnapshot(scope: .session(5), workbenchID: 3, sessionTarget: 9, text: "Export settings",
                                       goal: "Theirs", criteria: ["Their check"], revision: 1, ownRow: true,
                                       workbenchName: "acme-ops"))
        for _ in 0..<2 where model.save != .goalOnly || model.isStale {
            await center.reloadSheet(token: sheet.token)
        }
        XCTAssertEqual(model.save, .goalOnly)
        XCTAssertNil(center.sheetError)
        XCTAssertTrue(model.canSave)
        let content = try XCTUnwrap(center.sheet?.content)
        XCTAssertEqual(content.mode, .goal)
        XCTAssertEqual(content.lines, [])
        XCTAssertNil(content.body)
        XCTAssertEqual(content.warnings, [])

        let checks = runner.args("check").count
        runner.reply("set", #"{"ok":true}"#)
        try add("Docs", to: model)
        await center.confirmShown()
        XCTAssertNil(center.sheet)
        XCTAssertEqual(runner.args("set").count, 1)
        XCTAssertEqual(runner.args("arm").count, 1, "only the first, refused hand-over")
        XCTAssertEqual(runner.args("check").count, checks)
    }

    /// A failed arm check after a merge keeps Hand over off, even once who
    /// approves reads well again; only a check that succeeds lets it on.
    func testFailedRecheckKeepsHandOverOff() async throws {
        let runner = Runner()
        let store = Store(Self.stored)
        let (center, token) = try await refusedForReviews(runner, store)
        let model = try XCTUnwrap(center.sheet?.goal)
        store.set(Self.moved())
        runner.reply("settings", "", exitCode: 1, stderr: "error: locked")
        runner.reply("check", "", exitCode: 1, stderr: "error: locked")
        await center.reloadSheet(token: token)
        XCTAssertFalse(model.canSave)

        runner.reply("settings", Self.approvers(SetupFixtures.allWatchman))
        await center.retryReviews(token: token)
        XCTAssertEqual(model.reviews, .fixed(SetupFixtures.allWatchman))
        XCTAssertFalse(model.canSave, "the arm check has not succeeded yet")
        XCTAssertTrue(model.canReload)

        runner.reply("check", #"{"ok":true,"first_time":true,"protection_warning":"acme-api: main is not protected"}"#)
        await center.reloadSheet(token: token)
        XCTAssertTrue(model.canSave)
        XCTAssertEqual(center.sheet?.content.warnings, ["acme-api: main is not protected"])
    }

    /// A goal conflict right after a failed check: the next Reload still
    /// checks.
    func testGoalConflictAfterFailedRecheckChecksAgain() async throws {
        let runner = Runner()
        let store = Store(Self.stored)
        let (center, token) = try await refusedForReviews(runner, store)
        store.set(Self.moved())
        runner.reply("settings", Self.approvers(SetupFixtures.allWatchman))
        runner.reply("check", "", exitCode: 1, stderr: "error: locked")
        await center.reloadSheet(token: token)
        let checks = runner.args("check").count

        store.set(Self.moved("Theirs", ["Their check"], revision: 4))
        await center.reloadSheet(token: token)
        XCTAssertEqual(center.sheetError, Copy.changedElsewhere)

        runner.reply("check", #"{"ok":true,"first_time":true,"protection_warning":"acme-api: main is not protected"}"#)
        await center.reloadSheet(token: token)
        XCTAssertEqual(runner.args("check").count, checks + 1)
        XCTAssertEqual(center.sheet?.content.warnings, ["acme-api: main is not protected"])
        XCTAssertTrue(try XCTUnwrap(center.sheet?.goal).canSave)
    }

    /// The instruction-changed line survives the check after a merge, as the
    /// typed instruction does.
    func testRecheckKeepsTheNotice() async throws {
        let runner = Runner()
        let store = Store(Self.stored)
        let center = center(runner, store)
        let text = Text()
        struct Locked: Error {}
        let fails = Text()
        center.readInstruction = { _ in
            if fails.value == "yes" { throw Locked() }
            return text.value
        }
        center.openProjectSettings = { _ in }
        runner.reply("settings", Self.approvers([:]))
        _ = try await opened(center)
        try leave(center, "mine")
        fails.value = "yes"
        _ = try await opened(center)
        let token = try XCTUnwrap(center.sheet?.token)
        XCTAssertEqual(center.sheet?.content.notice, Copy.instructionNotRead)
        runner.reply("arm", #"{"ok":false,"error":"Who approves was set elsewhere. Check it, then hand over again"}"#,
                     exitCode: 1)
        await center.confirmShown("mine")
        XCTAssertEqual(center.sheetError, Copy.reviewsSetElsewhere)

        store.set(Self.moved())
        runner.reply("check", #"{"ok":true,"first_time":true}"#)
        await center.reloadSheet(token: token)
        XCTAssertNil(center.sheetError)
        XCTAssertEqual(center.sheet?.content.title, Copy.sheetTitle("#5"))
        XCTAssertEqual(center.sheet?.content.notice, Copy.instructionNotRead)
    }

    /// Reload after only who approves was refused finds the goal saved
    /// elsewhere too: as on any goal conflict, the typed text stays with the
    /// changed-elsewhere line, and only the next Reload replaces it.
    func testReviewsReloadFindsTheGoalChanged() async throws {
        let runner = Runner()
        runner.reply("settings", Self.approvers([:]))
        runner.reply("arm", #"{"ok":false,"error":"Who approves was set elsewhere. Check it, then hand over again"}"#,
                     exitCode: 1)
        let store = Store(Self.stored)
        let center = center(runner, store)
        let model = try await opened(center)
        let token = try XCTUnwrap(center.sheet?.token)
        model.goal = "Typed"
        await center.confirmShown()
        XCTAssertEqual(center.sheetError, Copy.reviewsSetElsewhere)

        store.set(Self.goal("Theirs", ["Their check"], revision: 4))
        runner.reply("settings", Self.approvers(SetupFixtures.allWatchman))
        await center.reloadSheet(token: token)
        XCTAssertEqual(center.sheetError, Copy.changedElsewhere)
        XCTAssertEqual(model.goal, "Typed")
        XCTAssertFalse(model.canSave)
        XCTAssertTrue(model.canReload)

        await center.reloadSheet(token: token)
        XCTAssertNil(center.sheetError)
        XCTAssertEqual(model.goal, "Theirs")
        XCTAssertEqual(texts(model), ["Their check"])
        XCTAssertEqual(model.reviews, .fixed(SetupFixtures.allWatchman))
    }

    /// The read-back finds a stored approver removed meanwhile: the row is
    /// asked again with the pre-fill and hint of that same read.
    func testTargetReadBackAsksARemovedRow() async throws {
        let runner = Runner()
        runner.reply("settings", WatchmanSetupFixtures.settings(source: "project", reviews: [.design: .me]))
        runner.reply("merge", #"{"stored":["review_spec","review_plan"]}"#)
        let hint = "Watchman approves designs on acme-api."
        runner.on("merge") {
            runner.reply("settings", WatchmanSetupFixtures.settings(
                source: "project", reviews: [.spec: .me, .plan: .me], reviewPreFill: [.design: .watchman],
                reviewHint: hint))
        }
        let center = center(runner, Store(Self.target("Ship it", ["Tests pass"], revision: 3)))
        let model = try await openedTarget(center)
        XCTAssertEqual(model.reviews, .ask(missing: [.spec, .plan], hint: SetupFixtures.reviewLastHint))
        XCTAssertEqual(model.reviewPick(.design), .me)
        model.pickReview(.plan, .me)
        await center.confirmShown()
        XCTAssertEqual(runner.args("merge").last, [
            "watchman", "settings", "set", "--workbench", "1", "--set", "review_spec=me", "--set", "review_plan=me",
            "--if-unset", "--json"
        ])
        XCTAssertEqual(runner.args("arm"), [])
        XCTAssertEqual(center.sheetError, Copy.reviewsToChoose)
        XCTAssertEqual(model.reviews, .ask(missing: [.design], hint: hint))
        XCTAssertEqual(model.reviewPick(.design), .watchman)
    }

    /// The tray leaves out sessions on projects without approvers, also when
    /// they chose who merges; nothing left: no Hand over.
    func testTrayLeavesOutUnchosenProjects() async throws {
        let runner = Runner()
        runner.on("check") {
            let args = runner.args("check").last ?? []
            let only = args.firstIndex(of: "--only").map { args[$0 + 1] }
            runner.reply("check", #"{"ok":true,"first_time":false,"sessions":[\#(only ?? "4,5,6")]}"#)
        }
        let goals = Goals([6], [4: .reviewsUnset, 5: .reviewsUnset])
        let center = tray(runner, goals)
        _ = await center.handAllRunning()
        XCTAssertEqual(center.sheet?.sessions, [6])
        XCTAssertEqual(center.sheet?.content.leftOut, WatchmanLeftOut(reviewsUnset: 2))
        XCTAssertNoThrow(try trayView(center).inspect().find(text: Copy.leftOutReviewsLine(2)))
        await center.confirmShown()
        XCTAssertEqual(runner.args("arm"), [Self.armAll("6")])

        goals.set([], [4: .reviewsUnset, 5: .noGoal, 6: .held])
        _ = await center.handAllRunning()
        XCTAssertEqual(center.sheet?.content.leftOut, WatchmanLeftOut(noGoal: 1, reviewsUnset: 1))
        XCTAssertNoThrow(try trayView(center).inspect().find(text: Copy.leftOutReviewsLine(1)))
        XCTAssertThrowsError(try trayView(center).inspect().find(button: "Hand over"))
    }
}
