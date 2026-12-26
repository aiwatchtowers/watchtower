import XCTest
import GRDB
@testable import WatchtowerCore
import WatchtowerTestSupport

/// The key launcher's matcher (spec §3.2, §6 "Launcher" rows).
@MainActor
final class KeyLauncherModelTests: XCTestCase {
    private static func row(
        _ id: Int64,
        _ name: String,
        state: QuickRunRow.State = .runnable,
        asksFirst: Bool = false
    ) -> QuickRunRow {
        QuickRunRow(id: id, name: name, group: .workbench(id: 1, name: "acme"), kind: .button,
                    asksFirst: asksFirst, state: state, lastRun: nil)
    }

    private let release = row(1, "Release", asksFirst: true)
    private let stage = row(2, "Deploy stage")
    private let test = row(3, "Deploy test")
    private let mail = row(4, "Mail digest", state: .disabled)

    private func model() -> KeyLauncherModel {
        KeyLauncherModel(rows: KeyLauncherRow.rows([release, stage, test, mail],
                                                   sequences: [1: "r", 2: "ds", 3: "dt", 4: "m"]))
    }

    private func code(_ label: Character) -> UInt16 { PhysicalKey.keyCode(label: label) ?? .max }

    private func states(_ model: KeyLauncherModel) -> [String: KeyLauncherModel.RowState] {
        Dictionary(uniqueKeysWithValues: model.visible.map { ($0.sequence, model.state(of: $0)) })
    }

    func testPrefixHighlightsAndFullSequenceRuns() {
        let model = model()
        XCTAssertEqual(model.visible.map(\.sequence), ["ds", "dt", "m", "r"], "sorted by sequence")
        XCTAssertNil(model.press(keyCode: code("d")))
        XCTAssertEqual(model.typed, "d")
        XCTAssertEqual(states(model), ["ds": .match(litCount: 1), "dt": .match(litCount: 1),
                                       "r": .dimmed, "m": .dimmed])
        XCTAssertEqual(model.selection, stage.id, "the first match is picked")
        XCTAssertEqual(model.press(keyCode: code("t")), .activate(test))
    }

    /// D14: the model never sees characters — the same key codes match
    /// while a Russian layout types `в` and `е`.
    func testMatchesByKeyCode() {
        let model = model()
        XCTAssertNil(model.press(keyCode: 2)) // the key labelled В/D
        XCTAssertEqual(model.press(keyCode: 17), .activate(test)) // Е/T
    }

    func testNoMatchKeepsTypedKeys() {
        let model = model()
        _ = model.press(keyCode: code("d"))
        XCTAssertEqual(model.press(keyCode: code("x")), .shake)
        XCTAssertEqual(model.typed, "d")
        XCTAssertEqual(model.press(keyCode: 44), .shake, "a key that is not a letter or digit")
        XCTAssertEqual(model.typed, "d")
        XCTAssertEqual(model.shakes, 2)
    }

    func testBackspace() {
        let model = model()
        _ = model.press(keyCode: code("d"))
        model.backspace()
        XCTAssertEqual(model.typed, "")
        XCTAssertNil(model.selection)
        XCTAssertTrue(states(model).values.allSatisfy { $0 == .match(litCount: 0) })
        model.backspace()
        XCTAssertEqual(model.typed, "")
    }

    func testArrowsAndReturnPickRow() {
        let model = model()
        XCTAssertNil(model.confirm(), "nothing picked yet")
        model.moveSelection(by: 1)
        model.moveSelection(by: 1)
        XCTAssertEqual(model.confirm(), .activate(test), "the second visible match")
        model.moveSelection(by: 5)
        XCTAssertEqual(model.selection, release.id, "clamped at the last")
        model.moveSelection(by: -1)
        XCTAssertEqual(model.selection, mail.id)

        _ = model.press(keyCode: code("d"))
        model.moveSelection(by: 1)
        XCTAssertEqual(model.confirm(), .activate(test), "arrows move among the matches only")
    }

    func testCancelRunsNothing() {
        let model = model()
        _ = model.press(keyCode: code("d"))
        XCTAssertEqual(model.cancel(), .close)
    }

    func testEmptyState() {
        let model = KeyLauncherModel(rows: KeyLauncherRow.rows([release], sequences: [:]))
        XCTAssertTrue(model.visible.isEmpty, "an unbound automation is not listed")
        XCTAssertEqual(model.press(keyCode: code("r")), .shake)
        XCTAssertEqual(model.confirm(), .openAutomations, "↩ is the empty state's Open Automations")
    }

    /// A failed refresh leaves nothing to activate: the rows shown before
    /// (read earlier) are not run by a key, an arrow or ↩.
    func testReadErrorActivatesNothing() {
        let model = model()
        _ = model.press(keyCode: code("d"))
        model.update(rows: KeyLauncherRow.rows([release, stage], sequences: [1: "r", 2: "ds"]),
                     loadError: "Could not read automations: locked")
        XCTAssertNil(model.selection)
        XCTAssertNotEqual(model.press(keyCode: code("r")), .activate(release), "a key runs nothing")
        model.moveSelection(by: 1)
        XCTAssertNil(model.selection, "↓ picks nothing")
        XCTAssertNil(model.confirm(), "↩ runs nothing")
    }

    /// The rows read after the panel came up replace the first ones: what was
    /// typed stays while a row still starts with it; a read error is kept.
    func testUpdateKeepsTypedKeys() {
        let model = model()
        _ = model.press(keyCode: code("d"))
        model.update(rows: KeyLauncherRow.rows([stage], sequences: [2: "ds"]), loadError: nil)
        XCTAssertEqual(model.typed, "d")
        XCTAssertEqual(model.selection, 2)
        model.update(rows: KeyLauncherRow.rows([release], sequences: [1: "r"]), loadError: nil)
        XCTAssertEqual(model.typed, "", "nothing starts with d any more")
        XCTAssertNil(model.selection)
        model.update(rows: [], loadError: "Could not read automations: locked")
        XCTAssertEqual(model.loadError, "Could not read automations: locked")
        XCTAssertNil(model.confirm(), "no Open Automations over a read error")
    }

    /// A re-read keeps a picked row that is still there; an arrow-picked row
    /// that went away leaves nothing picked (↩ must not run an unrelated recipe).
    func testUpdateKeepsOrClearsArrowSelection() {
        let model = model()
        model.moveSelection(by: 1)
        model.moveSelection(by: 1)
        XCTAssertEqual(model.selection, 3)
        model.update(rows: KeyLauncherRow.rows([release, stage, test], sequences: [1: "r", 2: "ds", 3: "dt"]),
                     loadError: nil)
        XCTAssertEqual(model.selection, 3, "the picked row survived")
        model.update(rows: KeyLauncherRow.rows([release, stage], sequences: [1: "r", 2: "ds"]), loadError: nil)
        XCTAssertNil(model.selection, "the picked row is gone: nothing is picked")
        XCTAssertNil(model.confirm())
    }

    /// What was typed stops matching after a re-read: the pick it made goes
    /// with it, so ↩ runs nothing bound to other keys.
    func testUpdateClearsPickOfTypedKeysThatNoLongerMatch() {
        let model = model()
        _ = model.press(keyCode: code("d"))
        XCTAssertEqual(model.selection, 2)
        model.update(rows: KeyLauncherRow.rows([release, stage, mail], sequences: [1: "r", 2: "x", 4: "m"]),
                     loadError: nil)
        XCTAssertEqual(model.typed, "")
        XCTAssertNil(model.selection, "the row picked by d is bound to x now")
        XCTAssertNil(model.confirm())
    }

    func testRowDetail() {
        let rows = KeyLauncherRow.rows([release, stage, mail, Self.row(5, "Notes", state: .running(runID: 9))],
                                       sequences: [1: "r", 2: "ds", 4: "m", 5: "n"])
        XCTAssertEqual(rows.map(\.detail), ["acme", "acme · disabled — ↩ opens it", "acme · ● running",
                                            "acme · asks before it runs"])
        let personal = KeyLauncherRow(row: QuickRunRow(id: 6, name: "Mail", group: .personal, kind: .manual,
                                                       asksFirst: false, state: .runnable, lastRun: nil),
                                      sequence: "q")
        XCTAssertEqual(personal.detail, "Personal")
    }

    /// A runnable recipe with a start form says so (mockup: "Personal · form");
    /// a row that opens its run or card does not.
    func testFormRowShowsHint() {
        let field = StartFormField(key: "project", label: "Project", type: .text)
        let form = KeyLauncherRow(row: QuickRunRow(id: 7, name: "Weekly project report", group: .personal, kind: .manual,
                                                   asksFirst: false, state: .runnable, lastRun: nil, inputs: [field]),
                                  sequence: "wr")
        XCTAssertEqual(form.detail, "Personal · form")
        let confirmForm = KeyLauncherRow(row: QuickRunRow(id: 9, name: "Deploy", group: .personal, kind: .button,
                                                          asksFirst: true, state: .runnable, lastRun: nil,
                                                          inputs: [field]),
                                         sequence: "dp")
        XCTAssertEqual(confirmForm.detail, "Personal · form", "the form is the confirmation: it never asks first")
        let unreadable = KeyLauncherRow(row: QuickRunRow(id: 8, name: "Odd", group: .personal, kind: .manual,
                                                         asksFirst: false, state: .running(runID: 3), lastRun: nil,
                                                         formUnreadable: true),
                                        sequence: "o")
        XCTAssertEqual(unreadable.detail, "Personal · ● running", "a running row opens the run, no form")
        let disabledForm = KeyLauncherRow(row: QuickRunRow(id: 10, name: "Old", group: .personal, kind: .manual,
                                                           asksFirst: false, state: .disabled, lastRun: nil,
                                                           inputs: [field]),
                                          sequence: "x")
        XCTAssertFalse(disabledForm.detail.contains("form"), "a disabled row opens its card")
    }

    // MARK: - Through QuickRunCenter

    /// A dimmed row's full sequence opens its card: `QuickRunCenter`'s
    /// palette rule, with the launcher's origin; the CLI runs nothing. A
    /// runnable one runs and is watched as `.keys`.
    func testDimmedRowOpensCard() async throws {
        let (pool, path) = try TestDatabase.createPool()
        defer { TestDatabase.cleanup(path: path) }
        let (disabled, notes) = try await pool.write { db -> (Int64, Int64) in
            (try TestDatabase.insertAutomation(db, slug: "mail", name: "Mail digest", enabled: false),
             try TestDatabase.insertAutomation(db, slug: "notes", name: "Notes"))
        }
        let runner = FakeCLIRunner(stdout: Data(#"{"run_id":1,"coalesced":false,"daemon_running":true}"#.utf8))
        let cli = AutomationsCLI(runner: runner)
        let noSleep: (Duration) async -> Void = { _ in }
        let vm = AutomationsViewModel(dbPool: pool, cli: cli, sleep: noSleep)
        let center = QuickRunCenter(dbPool: pool, viewModel: vm, notifier: SilentNotifier())
        center.reload()
        let model = KeyLauncherModel(rows: KeyLauncherRow.rows(center.rows, sequences: [disabled: "m", notes: "n"]))

        guard case let .activate(mailRow) = model.press(keyCode: code("m")) else { return XCTFail("m activates") }
        let opened = await center.activate(mailRow, origin: .keys)
        XCTAssertEqual(opened, .openedCard(disabled))
        XCTAssertEqual(runner.invocations, [], "a dimmed row runs nothing")

        guard case let .activate(notesRow) = model.press(keyCode: code("n")) else { return XCTFail("n activates") }
        _ = try await pool.write { db in try TestDatabase.insertAutomationRun(db, automationID: notes, status: "queued") }
        let started = await center.activate(notesRow, origin: .keys)
        XCTAssertEqual(started, .started(runID: 1))
        XCTAssertEqual(center.watched[1]?.origin, .keys)
    }
}

@MainActor
private final class SilentNotifier: AutomationRunNotifying {
    func runFinished(
        name: String,
        status: AutomationRunStatus,
        summary: String,
        error: String,
        automationID: Int64,
        runID: Int64
    ) {}
    func automationDisabled(name: String, reason: String, automationID: Int64, runID: Int64?) {}
    func automationsFailed(count: Int) {}
    func automationsDisabled(count: Int) {}
}
