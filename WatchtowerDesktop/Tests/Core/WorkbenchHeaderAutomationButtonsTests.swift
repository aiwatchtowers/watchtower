import XCTest
import GRDB
@testable import WatchtowerCore
import WatchtowerTestSupport

/// Records every CLI call and answers `run`; optionally holds `run` at a
/// gate until the test opens it.
private final class RecordingRunner: CLIRunnerProtocol, @unchecked Sendable {
    private let lock = NSLock()
    private let signal = StateSignal()
    private var recorded: [[String]] = []
    private var onRun: (@Sendable () throws -> Void)?
    private var holds = false
    private var gate: CheckedContinuation<Void, Never>?
    private var gateOpened = false

    var invocations: [[String]] { lock.withLock { recorded } }
    var isHolding: Bool { lock.withLock { gate != nil } }
    /// Returns once `condition` holds over this runner's state — its own
    /// signal (a held call reaching the gate calls `signal.changed()`), no clock.
    func until(_ condition: @escaping @Sendable (RecordingRunner) -> Bool) async {
        await signal.until { [self] in condition(self) }
    }

    func whenRun(_ body: @escaping @Sendable () throws -> Void) { lock.withLock { onRun = body } }
    func holdRun() { lock.withLock { holds = true } }

    func release() {
        let waiting: CheckedContinuation<Void, Never>? = lock.withLock {
            gateOpened = true
            defer { gate = nil }
            return gate
        }
        waiting?.resume()
    }

    func run(args: [String]) async throws -> Data {
        let (body, held) = lock.withLock {
            recorded.append(args)
            return (onRun, holds && args.count > 1 && args[1] == "run")
        }
        if held {
            await withCheckedContinuation { (continuation: CheckedContinuation<Void, Never>) in
                let resumeNow = lock.withLock {
                    if gateOpened { return true }
                    gate = continuation
                    return false
                }
                signal.changed()
                if resumeNow { continuation.resume() }
            }
        }
        try body?()
        return Data(#"{"run_id":9,"coalesced":false,"daemon_running":true}"#.utf8)
    }
}

@MainActor
final class WorkbenchHeaderAutomationButtonsTests: XCTestCase {
    private typealias Model = WorkbenchAutomationButtonsModel
    private var pool: DatabasePool!
    private var path = ""
    private var runner: RecordingRunner!

    override func setUp() async throws {
        try await super.setUp()
        (pool, path) = try TestDatabase.createPool()
        runner = RecordingRunner()
    }

    override func tearDown() async throws {
        runner.release()
        pool = nil
        TestDatabase.cleanup(path: path)
        try await super.tearDown()
    }

    private func makeViewModel() -> AutomationsViewModel {
        AutomationsViewModel(dbPool: pool, cli: AutomationsCLI(runner: runner)) { _ in }
    }

    private func button(
        _ slug: String = "deploy",
        label: String = "Deploy",
        confirm: Bool = false,
        state: AutomationHeaderButton.State = .runnable,
        activeRunID: Int64? = nil,
        id: Int64 = 1
    ) -> AutomationHeaderButton {
        AutomationHeaderButton(automationID: id, slug: slug, label: label, confirm: confirm, state: state,
                               activeRunID: activeRunID)
    }

    nonisolated private static func insertButton(_ db: Database, slug: String = "deploy", workbench: Int64) throws -> Int64 {
        try TestDatabase.insertAutomation(db, slug: slug, name: slug.capitalized, triggerKind: "button",
                                          triggerSpec: #"{"button":{"label":"Deploy","confirm":false}}"#,
                                          workbenchID: workbench)
    }

    // MARK: - Pure model

    func testRunnableStatesAndActions() {
        let cases: [(AutomationHeaderButton, Model.Action, String?)] = [
            (button(confirm: true), .confirmThenRun(label: "Deploy"), nil),
            (button(), .run, nil),
            (button(activeRunID: 42), .openRun(42), "Running — show the run"),
            (button(state: .needsConfirmation), .openConfirmSheet, "Needs your confirmation"),
            (button(state: .disabled), .openCard, "Disabled"),
            (button(state: .parseError), .openCard, "Parse error")
        ]
        for (b, action, help) in cases {
            XCTAssertEqual(Model.action(for: b), action, "\(b.state)")
            XCTAssertEqual(Model.help(for: b), help, "\(b.state)")
        }
    }

    /// An active run wins the help text as it wins the click, in any state:
    /// the help says what the click does.
    func testActiveRunHelpWinsOverState() {
        for state in [AutomationHeaderButton.State.runnable, .needsConfirmation, .disabled, .parseError] {
            let b = button(state: state, activeRunID: 7)
            XCTAssertEqual(Model.action(for: b), .openRun(7), "\(state)")
            XCTAssertEqual(Model.help(for: b), "Running — show the run", "\(state)")
        }
    }

    func testConfirmTrueAsksFirst() async throws {
        let b = button(confirm: true)
        XCTAssertEqual(Model.action(for: b), .confirmThenRun(label: "Deploy"))
        XCTAssertEqual(Model.confirmTitle(label: "Deploy"), "Run Deploy?")
        // The click itself runs nothing; only the dialog's **Run** does.
        let vm = makeViewModel()
        var opened: [(Int64, Int64?)] = []
        await Model.perform(Model.action(for: b), on: b, vm: vm) { opened.append(($0, $1)) }
        XCTAssertEqual(runner.invocations, [])
        XCTAssertTrue(opened.isEmpty)
        await Model.perform(.run, on: b, vm: vm) { opened.append(($0, $1)) }
        XCTAssertEqual(runner.invocations, [["automations", "run", "1", "--json"]])
    }

    func testIsAnyActive() {
        let idle = [button("alpha", label: "Alpha", id: 1), button("bravo", label: "Bravo", id: 2)]
        XCTAssertFalse(Model.isAnyActive(idle, busy: []))
        let running = idle + [button("charlie", label: "Charlie", activeRunID: 9, id: 3)]
        XCTAssertTrue(Model.isAnyActive(running, busy: []))
        XCTAssertTrue(Model.isAnyActive(idle, busy: [2]))
    }

    func testMenuTitleCarriesTheHelp() {
        XCTAssertEqual(Model.menuTitle(for: button("release", label: "Release")), "Release")
        XCTAssertEqual(
            Model.menuTitle(for: button("release", label: "Release", activeRunID: 5)),
            "Release — Running — show the run")
    }

    func testActiveRunShowsSpinnerAndOpensRun() async {
        let b = button(activeRunID: 42)
        XCTAssertTrue(Model.isSpinning(b, busy: false))
        XCTAssertTrue(Model.isSpinning(button(), busy: true), "the run call in flight spins too")
        XCTAssertFalse(Model.isSpinning(button(), busy: false))
        let vm = makeViewModel()
        var opened: [(Int64, Int64?)] = []
        await Model.perform(Model.action(for: b), on: b, vm: vm) { opened.append(($0, $1)) }
        XCTAssertEqual(opened.map(\.0), [1])
        XCTAssertEqual(opened.map(\.1), [42])
        XCTAssertEqual(runner.invocations, [], "an active run opens; it never starts another")
    }

    func testNeedsConfirmationOpensTheConfirmSheet() async {
        let b = button(state: .needsConfirmation)
        let vm = makeViewModel()
        var opened: [(Int64, Int64?)] = []
        await Model.perform(Model.action(for: b), on: b, vm: vm) { opened.append(($0, $1)) }
        XCTAssertEqual(vm.pendingConfirmID, 1)
        XCTAssertEqual(opened.map(\.0), [1])
        XCTAssertEqual(runner.invocations, [])
    }

    /// AUTO-09 (Desktop): a header button only queues. A click on a runnable
    /// button is exactly one `automations run <id> --json`; Swift runs no
    /// generator or shell and writes no row itself.
    func testAuto09_HeaderButtonOnlyQueues() async throws {
        let (p, id) = try await pool.write { db -> (Int64, Int64) in
            let p = try TestDatabase.insertWorkbench(db)
            return (p, try Self.insertButton(db, workbench: p))
        }
        let vm = makeViewModel()
        vm.refresh()
        let b = try XCTUnwrap(vm.headerButtons(projectID: p).first)
        XCTAssertEqual(Model.action(for: b), .run)
        var opened = 0
        await Model.perform(Model.action(for: b), on: b, vm: vm) { _, _ in opened += 1 }

        XCTAssertEqual(runner.invocations, [["automations", "run", String(id), "--json"]])
        XCTAssertEqual(opened, 0)
        let runs = try await pool.read { db in try Int.fetchOne(db, sql: "SELECT COUNT(*) FROM automation_runs") }
        XCTAssertEqual(runs, 0, "Swift writes no run; the CLI queues it")
    }

    /// A `confirm: true` button with a start form: the form is the
    /// confirmation (spec §3.1), so the click runs through it — no "Run …?"
    /// dialog first, one form, its values sent.
    func testConfirmRecipeWithInputsRunsThroughFormOnly() async throws {
        let (p, id) = try await pool.write { db -> (Int64, Int64) in
            let p = try TestDatabase.insertWorkbench(db)
            let id = try TestDatabase.insertAutomation(db, slug: "report", name: "ACME report", triggerKind: "button",
                                                       triggerSpec: #"{"button":{"label":"Report","confirm":true}}"#,
                                                       workbenchID: p)
            try db.execute(sql: "UPDATE automations SET inputs_json = ? WHERE id = ?",
                           arguments: [StartFormSample.inputsJSON, id])
            return (p, id)
        }
        let vm = makeViewModel()
        let presenter = RecordingStartFormPresenter()
        presenter.onPresent = { model, submit in
            model.setText("OPS", for: "project")
            _ = await submit(model.payload())
        }
        vm.launcher = AutomationRunLauncher(cli: AutomationsCLI(runner: runner), presenter: presenter)
        vm.refresh()
        let b = try XCTUnwrap(vm.headerButtons(projectID: p).first)
        XCTAssertTrue(b.confirm)
        XCTAssertTrue(b.hasInputs)
        XCTAssertEqual(Model.action(for: b), .run, "no dialog before the form")

        let ran = await Model.perform(Model.action(for: b), on: b, vm: vm) { _, _ in }

        XCTAssertTrue(ran)
        XCTAssertEqual(presenter.presented.count, 1)
        XCTAssertEqual(runner.invocations,
                       [["automations", "run", String(id), "--json", "--input", #"{"days":7,"project":"OPS"}"#]])
    }

    /// A `confirm: true` button and a workbench, `form` set or not.
    private func insertConfirmButton(form: Bool) async throws -> (workbench: Int64, id: Int64) {
        try await pool.write { db -> (Int64, Int64) in
            let p = try TestDatabase.insertWorkbench(db)
            let id = try TestDatabase.insertAutomation(db, slug: "report", name: "ACME report", triggerKind: "button",
                                                       triggerSpec: #"{"button":{"label":"Report","confirm":true}}"#,
                                                       workbenchID: p)
            if form { try Self.setInputs(db, id, StartFormSample.inputsJSON) }
            return (p, id)
        }
    }

    nonisolated private static func setInputs(_ db: Database, _ id: Int64, _ json: String) throws {
        try db.execute(sql: "UPDATE automations SET inputs_json = ? WHERE id = ?", arguments: [json, id])
    }

    /// A form added after the poll read the buttons is honoured at the
    /// click: no "Run …?" dialog, the form opens and its values are sent.
    func testFormAddedSinceThePollOpensTheForm() async throws {
        let (p, id) = try await insertConfirmButton(form: false)
        let vm = makeViewModel()
        let presenter = RecordingStartFormPresenter.submittingAsIs()
        vm.launcher = AutomationRunLauncher(cli: AutomationsCLI(runner: runner), presenter: presenter)
        vm.refresh()
        let stale = try XCTUnwrap(vm.headerButtons(projectID: p).first)
        XCTAssertEqual(Model.action(for: stale), .confirmThenRun(label: "Report"))
        try await pool.write { db in
            try Self.setInputs(db, id, #"[{"key":"project","label":"Project","type":"text","default":"WT"}]"#)
        }

        let clicked = try await Model.click(stale, vm: vm)
        let click = try XCTUnwrap(clicked)
        XCTAssertEqual(click.action, .run, "the form is the confirmation")
        await Model.perform(click, vm: vm) { _, _ in }

        XCTAssertEqual(presenter.presented.count, 1)
        XCTAssertEqual(runner.invocations, [["automations", "run", String(id), "--json", "--input", #"{"project":"WT"}"#]])
    }

    /// A `confirm: true` button whose form was removed since the poll
    /// still asks first, and the dialog's Run runs that same snapshot.
    func testFormRemovedSinceThePollStillAsksFirst() async throws {
        let (p, id) = try await insertConfirmButton(form: true)
        let vm = makeViewModel()
        let presenter = RecordingStartFormPresenter()
        vm.launcher = AutomationRunLauncher(cli: AutomationsCLI(runner: runner), presenter: presenter)
        vm.refresh()
        let stale = try XCTUnwrap(vm.headerButtons(projectID: p).first)
        XCTAssertEqual(Model.action(for: stale), .run)
        try await pool.write { db in try Self.setInputs(db, id, "[]") }

        let clicked = try await Model.click(stale, vm: vm)
        let click = try XCTUnwrap(clicked)
        XCTAssertEqual(click.action, .confirmThenRun(label: "Report"))
        XCTAssertEqual(runner.invocations, [], "the click itself runs nothing")
        await Model.perform(click.confirmed, vm: vm) { _, _ in }

        XCTAssertEqual(presenter.presented.count, 0)
        XCTAssertEqual(runner.invocations, [["automations", "run", String(id), "--json"]])
    }

    /// A failed read at the click is the menu's error, never the action the
    /// (stale) list showed.
    func testClickReadErrorIsShownNotTheListedAction() async throws {
        let (p, _) = try await insertConfirmButton(form: false)
        let vm = makeViewModel()
        vm.refresh()
        let b = try XCTUnwrap(vm.headerButtons(projectID: p).first)
        try await pool.write { db in try db.execute(sql: "ALTER TABLE automations RENAME TO automations_away") }
        var failed = false
        do {
            _ = try await Model.click(b, vm: vm)
        } catch {
            failed = true
        }
        try await pool.write { db in try db.execute(sql: "ALTER TABLE automations_away RENAME TO automations") }

        XCTAssertTrue(failed, "a failed read must not fall back to the listed action")
        XCTAssertEqual(runner.invocations, [])
    }

    /// Closing the menu's own read-error alert leaves the shared error (the
    /// Automations tab's) alone; closing an alert that showed it clears it.
    func testDismissingTheReadErrorKeepsTheSharedError() {
        let vm = makeViewModel()
        vm.lastError = "Delete failed"

        Model.dismissFailure(shown: "Could not read the automation: disk I/O error", vm: vm)
        XCTAssertEqual(vm.lastError, "Delete failed")

        Model.dismissFailure(shown: "Delete failed", vm: vm)
        XCTAssertNil(vm.lastError)
    }

    /// D15: a click while a form is up brings it forward and does nothing else.
    func testClickWhileAFormIsUpBringsItForward() async throws {
        let (p, id) = try await insertConfirmButton(form: true)
        let vm = makeViewModel()
        let presenter = RecordingStartFormPresenter()
        vm.launcher = AutomationRunLauncher(cli: AutomationsCLI(runner: runner), presenter: presenter)
        vm.refresh()
        let b = try XCTUnwrap(vm.headerButtons(projectID: p).first)
        var clickedWhileUp = false
        var second: Model.Click?
        presenter.onPresent = { _, _ in
            second = try? await Model.click(b, vm: vm)
            clickedWhileUp = true
        }

        await vm.runNow(id)

        XCTAssertTrue(clickedWhileUp)
        XCTAssertNil(second)
        XCTAssertEqual(presenter.broughtForward, 1)
        XCTAssertEqual(presenter.presented.count, 1)
    }

    // MARK: - View model

    func testHeaderButtonsPerWorkbenchReloadOnRefresh() throws {
        let (p, other) = try pool.write { db -> (Int64, Int64) in
            let p = try TestDatabase.insertWorkbench(db)
            let other = try TestDatabase.insertWorkbench(db, name: "other", folder: "/tmp/other")
            _ = try Self.insertButton(db, slug: "deploy", workbench: p)
            return (p, other)
        }
        let vm = makeViewModel()
        vm.refresh()
        XCTAssertEqual(vm.headerButtons(projectID: p).map(\.slug), ["deploy"])
        XCTAssertEqual(vm.headerButtons(projectID: other), [])

        try pool.write { db in _ = try Self.insertButton(db, slug: "release", workbench: other) }
        vm.refresh()
        XCTAssertEqual(vm.headerButtons(projectID: other).map(\.slug), ["release"])

        try pool.write { db in try db.execute(sql: "UPDATE automations SET removed_at = '2026-10-16T00:00:00Z'") }
        vm.refresh()
        XCTAssertEqual(vm.headerButtons(projectID: p), [])
        XCTAssertEqual(vm.headerButtons(projectID: other), [])
    }

    /// Lifecycle rule: clicked, the owner leaves the workbench while the call
    /// runs in the AppState-owned view model, and coming back shows the
    /// spinner of the queued run.
    func testRunSurvivesNavigation() async throws {
        let (p, id) = try await pool.write { db -> (Int64, Int64) in
            let p = try TestDatabase.insertWorkbench(db)
            return (p, try Self.insertButton(db, workbench: p))
        }
        let pool = try XCTUnwrap(self.pool)
        // The daemon side queues the run from another process.
        runner.whenRun {
            try pool.write { db in _ = try TestDatabase.insertAutomationRun(db, automationID: id, status: "queued") }
        }
        runner.holdRun()
        let vm = makeViewModel()
        vm.refresh()
        let b = try XCTUnwrap(vm.headerButtons(projectID: p).first)

        let task = Task { await Model.perform(Model.action(for: b), on: b, vm: vm) { _, _ in } }
        await runner.until { $0.isHolding }
        XCTAssertTrue(Model.isSpinning(b, busy: vm.busy[id] != nil))

        // Leaving the workbench drops the header view; the view model stays.
        runner.release()
        await task.value

        let back = try XCTUnwrap(vm.headerButtons(projectID: p).first)
        XCTAssertNotNil(back.activeRunID)
        XCTAssertTrue(Model.isSpinning(back, busy: vm.busy[id] != nil))
        XCTAssertEqual(Model.action(for: back), .openRun(try XCTUnwrap(back.activeRunID)))
    }
}
