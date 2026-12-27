import XCTest
import GRDB
@testable import WatchtowerCore
import WatchtowerTestSupport

@MainActor
private final class RecordingNotifier: AutomationRunNotifying {
    struct Notice: Equatable {
        let name: String
        let status: AutomationRunStatus
        let summary: String
        let error: String
        let automationID: Int64
        let runID: Int64
    }

    private(set) var notices: [Notice] = []

    func runFinished(
        name: String,
        status: AutomationRunStatus,
        summary: String,
        error: String,
        automationID: Int64,
        runID: Int64
    ) {
        notices.append(Notice(name: name, status: status, summary: summary, error: error,
                              automationID: automationID, runID: runID))
    }

    private(set) var disabledRunIDs: [Int64?] = []
    private(set) var failureCounts: [Int] = []

    func automationDisabled(name: String, reason: String, automationID: Int64, runID: Int64?) {
        disabledRunIDs.append(runID)
    }

    func automationsFailed(count: Int) {
        failureCounts.append(count)
    }

    func automationsDisabled(count: Int) {
        failureCounts.append(-count)
    }
}

/// Quick run's activation and finish watch (spec §12.7, Review Focus 8).
@MainActor
final class QuickRunCenterTests: XCTestCase {
    private var pool: DatabasePool!
    private var path = ""
    private var notifier: RecordingNotifier!
    private let now = Date(timeIntervalSince1970: 1_792_152_000) // 2026-10-16T12:00:00Z

    override func setUp() async throws {
        try await super.setUp()
        (pool, path) = try TestDatabase.createPool()
        notifier = RecordingNotifier()
    }

    override func tearDown() async throws {
        pool = nil
        TestDatabase.cleanup(path: path)
        try await super.tearDown()
    }

    /// `presenter`: the start form panel of the runs' launcher (none: a
    /// recipe with a form is refused, as where no panel can show it).
    private func make(
        _ runner: FakeCLIRunner,
        presenter: StartFormPresenting? = nil
    ) -> (QuickRunCenter, AutomationsViewModel) {
        let now = self.now
        let cli = AutomationsCLI(runner: runner)
        let vm = AutomationsViewModel(dbPool: pool, cli: cli, now: { now }, sleep: { _ in })
        vm.launcher = AutomationRunLauncher(cli: cli, presenter: presenter)
        let center = QuickRunCenter(dbPool: pool, viewModel: vm, notifier: notifier)
        return (center, vm)
    }

    private static func runJSON(_ runID: Int64, coalesced: Bool = false) -> Data {
        Data(#"{"run_id":\#(runID),"coalesced":\#(coalesced),"daemon_running":true}"#.utf8)
    }

    private func row(_ center: QuickRunCenter, _ id: Int64) throws -> QuickRunRow {
        center.reload()
        return try XCTUnwrap(center.rows.first { $0.id == id })
    }

    /// The daemon queues the run the CLI call asked for (after the palette read its row).
    private func queueRun(_ automationID: Int64, status: String = "queued") throws -> Int64 {
        try pool.write { db in try TestDatabase.insertAutomationRun(db, automationID: automationID, status: status) }
    }

    private func setStatus(_ runID: Int64, _ status: String) throws {
        try pool.write { db in
            try db.execute(sql: "UPDATE automation_runs SET status = ?, summary = 'done' WHERE id = ?",
                           arguments: [status, runID])
        }
    }

    /// `reload()` answers for this read only — the list and the workbench
    /// names — not a failure left over from an earlier one.
    func testReloadReportsThisReadsFailure() async throws {
        let (center, _) = make(FakeCLIRunner())
        XCTAssertNil(center.reload())
        try await pool.write { db in try db.execute(sql: "ALTER TABLE projects RENAME TO projects_gone") }
        let failure = center.reload()
        XCTAssertNotNil(failure, "a failed read is reported")
        try await pool.write { db in try db.execute(sql: "ALTER TABLE projects_gone RENAME TO projects") }
        XCTAssertNil(center.reload(), "the next good read reports nothing")
    }

    /// The list reads fine but the workbench names do not: reload() reports
    /// the names' failure, and nothing after the next good read.
    func testReloadReportsWorkbenchNamesFailure() async throws {
        let (center, _) = make(FakeCLIRunner())
        try await pool.write { db in try db.execute(sql: "ALTER TABLE projects RENAME COLUMN name TO name_gone") }
        let failure = center.reload()
        XCTAssertEqual(failure?.hasPrefix("Could not read workbenches"), true, failure ?? "nil")
        try await pool.write { db in try db.execute(sql: "ALTER TABLE projects RENAME COLUMN name_gone TO name") }
        XCTAssertNil(center.reload(), "the next good read reports nothing")
    }

    /// Quick run never lists drafts: its reload leaves them to the tab's read,
    /// so a draft saved after that read does not appear on a reload.
    func testReloadDoesNotReadDrafts() async throws {
        let (center, vm) = make(FakeCLIRunner())
        vm.refresh()
        XCTAssertEqual(vm.draftRows, [])
        try await pool.write { db in
            try db.execute(sql: """
                INSERT INTO chat_conversations (title, context_type, context_id, created_at, updated_at)
                VALUES ('New automation', 'automation_draft', 'd1', 0, 0)
                """)
            try AutomationDraftCacheQueries.append(db, conversationID: db.lastInsertedRowID,
                                                   entryJSON: #"{"recipe_text":"x","result":null,"error":"boom"}"# + "\n",
                                                   at: Date())
        }
        XCTAssertNil(center.reload())
        XCTAssertEqual(vm.draftRows, [], "the reload read no drafts")
        vm.refresh()
        XCTAssertEqual(vm.draftRows.count, 1, "the tab's read lists it")
    }

    func testRunnableRowRunsWithCLIArgs() async throws {
        let id = try await pool.write { db in try TestDatabase.insertAutomation(db, slug: "notes", name: "Notes") }
        let runner = FakeCLIRunner(stdout: Self.runJSON(1))
        let (center, vm) = make(runner)
        let notes = try row(center, id)
        XCTAssertEqual(notes.state, .runnable)
        let runID = try queueRun(id)
        XCTAssertEqual(runID, 1)
        let outcome = await center.activate(notes, origin: .palette)

        XCTAssertEqual(outcome, .started(runID: runID))
        XCTAssertEqual(runner.invocations, [["automations", "run", String(id), "--json"]])
        XCTAssertEqual(center.watched[runID], .init(automationID: id, name: "Notes", origin: .palette))
        XCTAssertTrue(center.hasWatchedRuns)
        XCTAssertEqual(vm.items.first?.activeRun?.id, runID, "the list was refreshed")
        XCTAssertEqual(center.rows.first?.state, .running(runID: runID))
    }

    func testConfirmRecipeRunsOnlyAfterRun() async throws {
        let id = try await pool.write { db in
            try TestDatabase.insertAutomation(db, slug: "release", name: "Release", triggerKind: "button",
                                              triggerSpec: #"{"button":{"label":"Release","confirm":true}}"#)
        }
        let runner = FakeCLIRunner(stdout: Self.runJSON(1))
        let (center, _) = make(runner)
        let release = try row(center, id)

        let outcome = await center.activate(release, origin: .tray)
        XCTAssertEqual(outcome, .askFirst)
        XCTAssertEqual(center.pendingConfirm, release)
        XCTAssertEqual(center.pendingOrigin, .tray, "the palette's sheet leaves it to the tray's alert")
        XCTAssertEqual(runner.invocations, [], "nothing runs before Run")

        center.cancelConfirm()
        XCTAssertNil(center.pendingConfirm)
        XCTAssertEqual(runner.invocations, [], "Cancel runs nothing")

        _ = await center.activate(release, origin: .tray)
        let runID = try queueRun(id)
        await center.confirmRun()
        XCTAssertEqual(runner.invocations, [["automations", "run", String(id), "--json"]])
        XCTAssertNil(center.pendingConfirm)
        XCTAssertEqual(center.watched[runID]?.origin, .tray)
    }

    func testDimmedRowOpensInsteadOfRunning() async throws {
        let (unconfirmed, disabled, broken) = try await pool.write { db -> (Int64, Int64, Int64) in
            (
                try TestDatabase.insertAutomation(db, slug: "a", name: "Unconfirmed", approvalHash: "h2",
                                                  confirmedHash: "h1"),
                try TestDatabase.insertAutomation(db, slug: "b", name: "Disabled", enabled: false),
                try TestDatabase.insertAutomation(db, slug: "c", name: "Broken", parseError: "line 1: bad")
            )
        }
        let runner = FakeCLIRunner(stdout: Self.runJSON(1))
        let (center, vm) = make(runner)
        var shownTab = 0
        center.showAutomationsTab = { shownTab += 1 }

        let first = await center.activate(try row(center, unconfirmed), origin: .palette)
        XCTAssertEqual(first, .openedConfirmation)
        XCTAssertEqual(vm.pendingConfirmID, unconfirmed, "the tab opens its card, whose banner leads to the editor")
        XCTAssertEqual(vm.selectedID, unconfirmed)

        let second = await center.activate(try row(center, disabled), origin: .palette)
        XCTAssertEqual(second, .openedCard(disabled))
        XCTAssertEqual(vm.selectedID, disabled)

        let third = await center.activate(try row(center, broken), origin: .tray)
        XCTAssertEqual(third, .openedCard(broken))

        XCTAssertEqual(runner.invocations, [], "a dimmed row runs nothing")
        XCTAssertEqual(shownTab, 3)
        XCTAssertNil(center.pendingConfirm)
        XCTAssertFalse(center.hasWatchedRuns)
    }

    func testRunningRowOpensRun() async throws {
        let (id, runID) = try await pool.write { db -> (Int64, Int64) in
            let id = try TestDatabase.insertAutomation(db)
            return (id, try TestDatabase.insertAutomationRun(db, automationID: id, status: "running"))
        }
        let runner = FakeCLIRunner()
        let (center, vm) = make(runner)
        let outcome = await center.activate(try row(center, id), origin: .palette)
        XCTAssertEqual(outcome, .openedRun(runID))
        XCTAssertEqual(vm.selectedID, id)
        XCTAssertEqual(vm.expandedRuns, [runID])
        XCTAssertEqual(runner.invocations, [])
    }

    func testCLIRefusalSurfacesStderr() async throws {
        let id = try await pool.write { db in try TestDatabase.insertAutomation(db) }
        let stderr = "cannot run: automation 7 is not confirmed\n"
        let runner = FakeCLIRunner(error: CLIRunnerError.nonZeroExit(code: 1, stderr: stderr))
        let (center, _) = make(runner)
        let outcome = await center.activate(try row(center, id), origin: .palette)
        let text = "cannot run: automation 7 is not confirmed"
        XCTAssertEqual(outcome, .refused(text))
        XCTAssertEqual(center.lastError, text)
        XCTAssertFalse(center.hasWatchedRuns)
        XCTAssertEqual(runner.invocations.count, 1, "nothing is retried")
    }

    func testCoalescedRunIsWatched() async throws {
        let id = try await pool.write { db in try TestDatabase.insertAutomation(db, name: "Digest") }
        let runner = FakeCLIRunner(stdout: Self.runJSON(5, coalesced: true))
        let (center, _) = make(runner)
        let digest = try row(center, id)
        // A schedule queued run 5 after the palette read the row; the CLI coalesced into it.
        try await pool.write { db in
            for _ in 1...4 { try TestDatabase.insertAutomationRun(db, automationID: id) }
            try TestDatabase.insertAutomationRun(db, automationID: id, status: "running")
        }
        let outcome = await center.activate(digest, origin: .palette)
        XCTAssertEqual(outcome, .coalesced(runID: 5))
        XCTAssertNotNil(center.watched[5])

        try setStatus(5, "succeeded")
        await center.checkWatched()
        XCTAssertEqual(notifier.notices, [.init(name: "Digest", status: .succeeded, summary: "done", error: "",
                                                automationID: id, runID: 5)])
    }

    func testWatchedRunReadByIDNotFromList() async throws {
        let id = try await pool.write { db in try TestDatabase.insertAutomation(db) }
        let runner = FakeCLIRunner(stdout: Self.runJSON(5))
        let (center, vm) = make(runner)
        let picked = try row(center, id)
        try await pool.write { db in
            for _ in 1...4 { try TestDatabase.insertAutomationRun(db, automationID: id) }
            try TestDatabase.insertAutomationRun(db, automationID: id, status: "running") // 5
        }
        _ = await center.activate(picked, origin: .palette)

        try setStatus(5, "failed")
        let newer = try await pool.write { db in
            try TestDatabase.insertAutomationRun(db, automationID: id, status: "running")
        }
        vm.refresh()
        XCTAssertEqual(vm.items.first?.activeRun?.id, newer, "the list already shows the newer run")
        await center.checkWatched()
        await center.checkWatched()
        XCTAssertEqual(notifier.notices.map(\.runID), [5])
        XCTAssertEqual(notifier.notices.first?.status, .failed)
    }

    func testFinishNoticeOncePerWatchedRun() async throws {
        let id = try await pool.write { db in try TestDatabase.insertAutomation(db) }
        let runner = FakeCLIRunner(stdout: Self.runJSON(1))
        let (center, _) = make(runner)
        let picked = try row(center, id)
        let runID = try queueRun(id, status: "running")
        _ = await center.activate(picked, origin: .palette)

        await center.checkWatched()
        XCTAssertEqual(notifier.notices, [], "still running")
        try setStatus(runID, "succeeded")
        await center.checkWatched()
        await center.checkWatched()
        XCTAssertEqual(notifier.notices.count, 1)
        XCTAssertEqual(center.watched, [:])
    }

    /// #584 F1: the daemon disabled the automation during the watched run;
    /// the failure watch's "was disabled" notice is the one banner, so the
    /// quick-run notice never overwrites it.
    func testNoFinishNoticeWhenTheRunDisabledItsAutomation() async throws {
        let id = try await pool.write { db in try TestDatabase.insertAutomation(db) }
        let runner = FakeCLIRunner(stdout: Self.runJSON(1))
        let (center, _) = make(runner)
        let picked = try row(center, id)
        let runID = try queueRun(id, status: "running")
        _ = await center.activate(picked, origin: .palette)

        try await pool.write { db in
            try db.execute(sql: """
                UPDATE automations SET enabled = 0, disabled_reason = 'runaway script',
                    disabled_at = '2026-10-01T09:05:00Z' WHERE id = ?
                """, arguments: [id])
        }
        try setStatus(runID, "timed_out")
        await center.checkWatched()
        XCTAssertEqual(notifier.notices, [])
        XCTAssertEqual(center.watched, [:])
    }

    func testWatchDropsVanishedRunSilently() async throws {
        let id = try await pool.write { db in try TestDatabase.insertAutomation(db) }
        let runner = FakeCLIRunner(stdout: Self.runJSON(1))
        let (center, _) = make(runner)
        let picked = try row(center, id)
        let runID = try queueRun(id, status: "running")
        _ = await center.activate(picked, origin: .palette)

        try await pool.write { db in
            try db.execute(sql: "DELETE FROM automation_runs WHERE automation_id = ?", arguments: [id])
            try db.execute(sql: "DELETE FROM automations WHERE id = ?", arguments: [id])
        }
        await center.checkWatched()
        XCTAssertEqual(center.watched, [:])
        XCTAssertEqual(notifier.notices, [])
    }

    func testRunsNotStartedHereAreNotNotified() async throws {
        let (id, runID) = try await pool.write { db -> (Int64, Int64) in
            let id = try TestDatabase.insertAutomation(db)
            return (id, try TestDatabase.insertAutomationRun(db, automationID: id, status: "running"))
        }
        let runner = FakeCLIRunner(stdout: Self.runJSON(runID))
        let (center, vm) = make(runner)
        // Started from the card (or a schedule), not from quick run.
        await vm.runNow(id)
        try setStatus(runID, "succeeded")
        await center.checkWatched()
        XCTAssertEqual(notifier.notices, [])
        XCTAssertFalse(center.hasWatchedRuns)
    }

    func testWatchSurvivesClosedPalette() async throws {
        let id = try await pool.write { db in try TestDatabase.insertAutomation(db) }
        let runner = FakeCLIRunner(stdout: Self.runJSON(1))
        let (center, vm) = make(runner)
        let picked = try row(center, id)
        let runID = try queueRun(id, status: "running")
        _ = await center.activate(picked, origin: .palette)
        // The palette closed; the owner is on another tab.
        vm.setTabVisible(true)
        vm.setTabVisible(false)

        try setStatus(runID, "timed_out")
        await center.checkWatched()
        XCTAssertEqual(notifier.notices.map(\.status), [.timedOut])
    }

    /// A check whose task was cancelled (the poll restarted) is no result:
    /// no error on the quick run surfaces, and the run stays watched.
    func testCancelledCheckIsNotAReadError() async throws {
        let id = try await pool.write { db in try TestDatabase.insertAutomation(db, slug: "notes", name: "Notes") }
        let (center, _) = make(FakeCLIRunner(stdout: Self.runJSON(1)))
        let notes = try row(center, id)
        let runID = try queueRun(id)
        _ = await center.activate(notes, origin: .palette)
        try setStatus(runID, "succeeded")

        let check = Task {
            withUnsafeCurrentTask { $0?.cancel() }
            await center.checkWatched()
        }
        await check.value
        XCTAssertNil(center.lastError)
        XCTAssertTrue(center.hasWatchedRuns, "the cancelled check read nothing")
        XCTAssertEqual(notifier.notices, [])

        await center.checkWatched()
        XCTAssertEqual(notifier.notices.map(\.runID), [runID], "the next check finds the ended run")
    }

    // MARK: - Start form (spec §3.1)

    /// A `confirm: true` button recipe with a start form, as the indexer writes it.
    private func insertFormRecipe() throws -> Int64 {
        try pool.write { db in
            let id = try TestDatabase.insertAutomation(db, slug: "report", name: "ACME report", triggerKind: "button",
                                                       triggerSpec: #"{"button":{"label":"Report","confirm":true}}"#)
            try db.execute(sql: "UPDATE automations SET inputs_json = ? WHERE id = ?",
                           arguments: [StartFormSample.inputsJSON, id])
            return id
        }
    }

    /// The form is the confirmation: no "Run …?" sheet first, one form, its
    /// values sent as `--input`, and the run watched from where it started.
    func testInputsRecipeRunsThroughForm() async throws {
        let id = try insertFormRecipe()
        let runner = FakeCLIRunner(stdout: Self.runJSON(1))
        let presenter = RecordingStartFormPresenter()
        presenter.onPresent = { model, submit in
            model.setText("OPS", for: "project")
            _ = await submit(model.payload())
        }
        let (center, _) = make(runner, presenter: presenter)
        let report = try row(center, id)
        XCTAssertTrue(report.asksFirst)
        XCTAssertEqual(report.inputs.map(\.key), ["project", "days"])
        let runID = try queueRun(id)

        let outcome = await center.activate(report, origin: .palette)

        XCTAssertEqual(outcome, .started(runID: runID))
        XCTAssertNil(center.pendingConfirm, "no confirm sheet before the form")
        XCTAssertEqual(presenter.presented.count, 1)
        XCTAssertEqual(presenter.presented.first?.subject.name, "ACME report")
        XCTAssertEqual(runner.invocations,
                       [["automations", "run", String(id), "--json", "--input", #"{"days":7,"project":"OPS"}"#]])
        XCTAssertEqual(center.watched[runID], .init(automationID: id, name: "ACME report", origin: .palette))
    }

    func testInputsFormCancelledRunsNothing() async throws {
        let id = try insertFormRecipe()
        let runner = FakeCLIRunner(stdout: Self.runJSON(1))
        let presenter = RecordingStartFormPresenter()
        let (center, _) = make(runner, presenter: presenter)

        let outcome = await center.activate(try row(center, id), origin: .palette)

        XCTAssertEqual(outcome, .cancelled)
        XCTAssertEqual(presenter.presented.count, 1)
        XCTAssertNil(center.lastError)
        XCTAssertNil(center.pendingConfirm)
        XCTAssertFalse(center.hasWatchedRuns)
        XCTAssertEqual(runner.invocations, [])
    }

    private func setInputs(_ id: Int64, _ json: String) throws {
        try pool.write { db in
            try db.execute(sql: "UPDATE automations SET inputs_json = ? WHERE id = ?", arguments: [json, id])
        }
    }

    /// A form added after the palette read its rows is honoured at ↩: the
    /// form opens (and is the confirmation), never a bare run or a sheet.
    func testFormAddedSinceTheListOpensIt() async throws {
        let id = try insertFormRecipe()
        try setInputs(id, "[]")
        let presenter = RecordingStartFormPresenter()
        let (center, _) = make(FakeCLIRunner(stdout: Self.runJSON(1)), presenter: presenter)
        let stale = try row(center, id)
        XCTAssertTrue(stale.inputs.isEmpty)
        try setInputs(id, StartFormSample.inputsJSON)

        let outcome = await center.activate(stale, origin: .palette)

        XCTAssertEqual(outcome, .cancelled, "the form came up and was closed")
        XCTAssertEqual(presenter.presented.map { $0.subject.inputs.map(\.key) }, [["project", "days"]])
        XCTAssertNil(center.pendingConfirm, "the form is the confirmation")
    }

    /// A `confirm: true` recipe whose form was removed since still asks first.
    func testFormRemovedSinceTheListStillAsksFirst() async throws {
        let id = try insertFormRecipe()
        let runner = FakeCLIRunner(stdout: Self.runJSON(1))
        let presenter = RecordingStartFormPresenter()
        let (center, _) = make(runner, presenter: presenter)
        let stale = try row(center, id)
        XCTAssertFalse(stale.inputs.isEmpty)
        try setInputs(id, "[]")

        let outcome = await center.activate(stale, origin: .palette)

        XCTAssertEqual(outcome, .askFirst)
        XCTAssertEqual(center.pendingConfirm?.inputs, [], "the sheet's Run runs the current recipe")
        XCTAssertEqual(presenter.presented.count, 0)
        XCTAssertEqual(runner.invocations, [])
    }

    /// D15: with a form up, a `confirm: true` row brings it forward — no
    /// "Run …?" sheet over it.
    func testOpenFormComesForwardBeforeAskFirst() async throws {
        let formID = try insertFormRecipe()
        let askID = try await pool.write { db in
            try TestDatabase.insertAutomation(db, slug: "ask", name: "Ask", triggerKind: "button",
                                              triggerSpec: #"{"button":{"label":"Ask","confirm":true}}"#)
        }
        let presenter = RecordingStartFormPresenter()
        let (center, _) = make(FakeCLIRunner(stdout: Self.runJSON(1)), presenter: presenter)
        let ask = try row(center, askID)
        var second: QuickRunCenter.Outcome?
        presenter.onPresent = { _, _ in second = await center.activate(ask, origin: .palette) }

        _ = await center.activate(try row(center, formID), origin: .palette)

        XCTAssertEqual(second, .cancelled)
        XCTAssertEqual(presenter.broughtForward, 1)
        XCTAssertNil(center.pendingConfirm)
    }

    /// A `confirm: true` recipe whose form this build cannot read is refused
    /// up front: no "Run …?" question before the refusal.
    func testUnreadableFormRefusedBeforeAskFirst() async throws {
        let id = try insertFormRecipe()
        try setInputs(id, #"[{"key":"x"}]"#)
        let runner = FakeCLIRunner(stdout: Self.runJSON(1))
        let (center, _) = make(runner, presenter: RecordingStartFormPresenter())
        let report = try row(center, id)
        XCTAssertTrue(report.formUnreadable)

        let outcome = await center.activate(report, origin: .palette)

        XCTAssertEqual(outcome, .refused(AutomationRunLauncher.formUnreadableMessage))
        XCTAssertNil(center.pendingConfirm)
        XCTAssertEqual(runner.invocations, [])
    }

    /// A palette or tray form's Run while a turn-off of the same automation
    /// is on its way sends nothing: the form says to wait, Run works again.
    func testFormRunWhileAChangeIsOnItsWayWaits() async throws {
        let id = try insertFormRecipe()
        let runner = FakeCLIRunner(stdout: Self.runJSON(1))
        let gate = HeldCall()
        runner.onRun = { args in
            if args.count > 1, args[1] == "disable" { await gate.hold() }
        }
        let presenter = RecordingStartFormPresenter()
        let (center, vm) = make(runner, presenter: presenter)
        let report = try row(center, id)
        var answer: String?
        presenter.onPresent = { model, submit in
            let toggle = Task { await vm.setEnabled(id, false) }
            await gate.untilHeld()
            model.setText("OPS", for: "project")
            answer = await submit(model.payload())
            await gate.release()
            _ = await toggle.value
        }

        let outcome = await center.activate(report, origin: .tray)

        XCTAssertEqual(outcome, .cancelled)
        XCTAssertTrue(answer?.hasPrefix("Wait for") ?? false, "got \(String(describing: answer))")
        XCTAssertFalse(runner.invocations.contains { $0.count > 1 && $0[1] == "run" })
    }
}

extension QuickRunCenterTests {
    private func openRow(_ center: QuickRunCenter, _ id: Int64) async throws -> QuickRunRow {
        let found = try await center.deckAutomation(id: id)
        return try XCTUnwrap(found).row
    }

    /// One read: the automation, the row a start needs, and whether a run of
    /// this automation has not ended.
    func testDeckAutomationReadsTheRowAndItsActiveRun() async throws {
        let formID = try insertFormRecipe()
        let other = try await pool.write { db in
            let other = try TestDatabase.insertAutomation(db, slug: "nightly-check", name: "Nightly check")
            try TestDatabase.insertAutomationRun(db, automationID: other, status: "running")
            return other
        }
        let (center, _) = make(FakeCLIRunner())

        let form = try await center.deckAutomation(id: formID)
        XCTAssertEqual(form?.automation.id, formID)
        XCTAssertEqual(form?.row.id, formID)
        XCTAssertEqual(form?.row.name, "ACME report")
        XCTAssertEqual(form?.row.inputs.map(\.key), ["project", "days"])
        XCTAssertEqual(form?.hasActiveRun, false, "another automation's run does not count")

        let running = try await center.deckAutomation(id: other)
        XCTAssertEqual(running?.hasActiveRun, true)
        let gone = try await center.deckAutomation(id: other + 1)
        XCTAssertNil(gone)
    }

    /// The names' read after a deck start is the palette's business only: the
    /// run started, and the error the palette and the "Run?" sheet show stays.
    func testAFailedReadOfTheNamesAfterADeckStart() async throws {
        let id = try await pool.write { db in
            try TestDatabase.insertAutomation(db, slug: "nightly-check", name: "Nightly check")
        }
        let runner = FakeCLIRunner(stdout: Self.runJSON(1))
        let (center, _) = make(runner)
        let picked = try row(center, id)
        let pool = try XCTUnwrap(pool)
        runner.onRun = { _ in
            do {
                try await pool.write { db in try db.execute(sql: "ALTER TABLE projects RENAME TO projects_gone") }
            } catch {
                XCTFail("\(error)")
            }
        }
        center.lastError = "an earlier error"

        let deck = try await center.startFromDeck(try await openRow(center, id)) { XCTFail("no form to open") }
        XCTAssertEqual(deck, .started(runID: 1))
        XCTAssertEqual(center.lastError, "an earlier error")
        XCTAssertEqual(center.watched[1], .init(automationID: id, name: "Nightly check", origin: .deck))
        XCTAssertEqual(runner.invocations, [["automations", "run", String(id), "--json"]])

        try await pool.write { db in try db.execute(sql: "ALTER TABLE projects_gone RENAME TO projects") }
        let palette = await center.activate(picked, origin: .palette)
        XCTAssertEqual(palette, .started(runID: 1))
        XCTAssertEqual(center.lastError?.hasPrefix("Could not read workbenches"), true, center.lastError ?? "nil")
    }
}

extension QuickRunCenterTests {
    /// The automation is held only while one Run's CLI call is on its way:
    /// after a refusal the form stays up with the automation free, and the
    /// corrected retry in the same form runs.
    func testRefusedFormRunFreesTheAutomationForTheRetry() async throws {
        let id = try insertFormRecipe()
        let runner = FakeCLIRunner(stdout: Self.runJSON(1))
        runner.shouldThrow = CLIRunnerError.nonZeroExit(code: 1, stderr: "the start form changed; run it again")
        let presenter = RecordingStartFormPresenter()
        let (center, vm) = make(runner, presenter: presenter)
        let report = try row(center, id)
        let runID = try queueRun(id)
        var busyAfterRefusal: AutomationsViewModel.Operation?
        var retry: String? = "not sent"
        presenter.onPresent = { model, submit in
            model.setText("OPS", for: "project")
            _ = await submit(model.payload())
            busyAfterRefusal = vm.busy[id]
            runner.shouldThrow = nil
            retry = await submit(model.payload())
        }

        let outcome = await center.activate(report, origin: .palette)

        XCTAssertNil(busyAfterRefusal, "a refused attempt frees the automation")
        XCTAssertNil(retry, "the retry ran")
        XCTAssertEqual(outcome, .started(runID: runID))
        XCTAssertNil(vm.busy[id])
    }

    /// A run already on its way (the card's) does not hold a palette run of
    /// a recipe without a form: it reaches the CLI, which coalesces it (AUTO-09).
    func testRunInFlightLetsAFormlessQuickRunCoalesce() async throws {
        let id = try await pool.write { db in try TestDatabase.insertAutomation(db, slug: "digest", name: "Digest") }
        let runner = FakeCLIRunner(stdout: Self.runJSON(1, coalesced: true))
        let gate = HeldCall()
        runner.onRun = { args in
            if args.count > 1, args[1] == "run" { await gate.holdFirst() }
        }
        let (center, vm) = make(runner)
        let digest = try row(center, id)
        let card = Task { await vm.runNow(id) }
        await gate.untilHeld()
        XCTAssertEqual(vm.busy[id], .running)

        let outcome = await center.activate(digest, origin: .palette)
        await gate.release()
        _ = await card.value

        XCTAssertEqual(outcome, .coalesced(runID: 1))
        XCTAssertEqual(runner.invocations.filter { $0.count > 1 && $0[1] == "run" }.count, 2)
        XCTAssertNil(center.lastError)
    }
}

extension QuickRunCenterTests {
    /// A card run and a palette run of the same recipe overlap: the card is
    /// busy until the last of the two calls ends, whichever ends first.
    func testOverlappingRunsKeepTheCardBusyUntilTheLastEnds() async throws {
        for cardEndsFirst in [true, false] {
            let id = try await pool.write { db in
                try TestDatabase.insertAutomation(db, slug: "digest-\(cardEndsFirst)", name: "Digest")
            }
            let runner = FakeCLIRunner(stdout: Self.runJSON(1, coalesced: true))
            let gates = CallGates()
            runner.onRun = { args in
                if args.count > 1, args[1] == "run" { await gates.hold() }
            }
            let (center, vm) = make(runner)
            let digest = try row(center, id)
            let card = Task { await vm.runNow(id) }
            let palette = Task<QuickRunCenter.Outcome?, Never> {
                guard await Self.arrived(1, at: gates, unless: { _ = await card.value }) else { return nil }
                return await center.activate(digest, origin: .palette)
            }
            guard await Self.arrived(2, at: gates, unless: { _ = await card.value }, { _ = await palette.value }) else {
                XCTFail("both calls should reach the CLI (card ends first: \(cardEndsFirst))")
                await gates.releaseAll()
                _ = await card.value
                _ = await palette.value
                return
            }
            XCTAssertNotNil(vm.busy[id])

            let (first, second): (Int, Int) = cardEndsFirst ? (0, 1) : (1, 0)
            await gates.release(first)
            if cardEndsFirst { _ = await card.value } else { _ = await palette.value }
            XCTAssertNotNil(vm.busy[id], "one call still on its way (card ends first: \(cardEndsFirst))")
            await gates.release(second)
            if cardEndsFirst { _ = await palette.value } else { _ = await card.value }
            XCTAssertNil(vm.busy[id], "both ended (card ends first: \(cardEndsFirst))")
        }
    }

    /// True once `calls` calls reached the gates; false as soon as one of
    /// `tasks` ended before that (a call that never comes) — no clock.
    private static func arrived(
        _ calls: Int, at gates: CallGates, unless tasks: (@Sendable () async -> Void)...
    ) async -> Bool {
        for ended in tasks {
            Task {
                await ended()
                await gates.wakeWaiters()
            }
        }
        await gates.untilHeld(calls)
        return await gates.arrived >= calls
    }
}

/// Holds every call; `release(n)` lets the n-th (from 0) through, and
/// `untilHeld(k)` returns once k calls wait — signals, no clock.
private actor CallGates {
    private var held: [Int: CheckedContinuation<Void, Never>] = [:]
    private var released: Set<Int> = []
    private var count = 0
    private var gaveUp = false
    private var waiters: [(Int, CheckedContinuation<Void, Never>)] = []

    func hold() async {
        let index = count
        count += 1
        guard !released.contains(index) else { return }
        await withCheckedContinuation { continuation in
            held[index] = continuation
            let ready = waiters.filter { count >= $0.0 }
            waiters.removeAll { count >= $0.0 }
            ready.forEach { $0.1.resume() }
        }
    }

    func untilHeld(_ calls: Int) async {
        guard !gaveUp, held.count + released.count < calls else { return }
        await withCheckedContinuation { waiters.append((calls, $0)) }
    }

    func release(_ index: Int) {
        released.insert(index)
        held.removeValue(forKey: index)?.resume()
    }

    /// How many calls reached `hold()`.
    var arrived: Int { count }

    /// Lets every `untilHeld` return, now and later (a call that will
    /// never come).
    func wakeWaiters() {
        gaveUp = true
        let ready = waiters
        waiters.removeAll()
        ready.forEach { $0.1.resume() }
    }

    /// Lets every call through, held now or later (a failed test's cleanup).
    func releaseAll() {
        released.formUnion(0..<(count + 2))
        let all = held
        held.removeAll()
        all.values.forEach { $0.resume() }
    }
}

/// One held CLI call: `hold()` waits until `release()`; `untilHeld()`
/// returns once a call waits — signals, no clock.
private actor HeldCall {
    private var held: CheckedContinuation<Void, Never>?
    private var waiters: [CheckedContinuation<Void, Never>] = []
    private var released = false
    private var calls = 0

    /// Holds only the first call; later ones go straight through.
    func holdFirst() async {
        calls += 1
        if calls == 1 { await hold() }
    }

    func hold() async {
        guard !released else { return }
        await withCheckedContinuation { continuation in
            held = continuation
            waiters.forEach { $0.resume() }
            waiters = []
        }
    }

    func untilHeld() async {
        guard held == nil else { return }
        await withCheckedContinuation { waiters.append($0) }
    }

    func release() {
        released = true
        held?.resume()
        held = nil
    }
}
