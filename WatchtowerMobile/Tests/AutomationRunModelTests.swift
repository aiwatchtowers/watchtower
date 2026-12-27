import WatchtowerKit
import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// The Automations segment's run as the navigation keeps it (iPhone Duo final review F4, C2, C3): its start form on
/// the Workbench tab's host, its Run through the writer, what a dismissal from the navigation's side leaves, and
/// when the navigation drops it. The demo hub's acme workbench, with the run made as the segment makes it.
@MainActor
final class AutomationRunModelTests: XCTestCase {
    private static let note = StartFormField(key: "note", label: "Note", type: .text, options: [], defaultValue: nil, required: false)

    private func demo() async throws -> AppEnvironment {
        try await WorkbenchHostedDemo.root(self).env
    }

    private func run(_ env: AppEnvironment) -> AutomationRunModel {
        WorkbenchAutomationsView.run(DemoSeed.acmeID, replica: env.workbenchReplica, writer: env.boardWriter, env: env)
    }

    /// The demo's "Release notes" (asks first, no form).
    private func release(_ env: AppEnvironment) throws -> WorkbenchAutomation {
        try XCTUnwrap(env.workbenchReplica.snapshot.workbench(DemoSeed.acmeID)?.automations?.first)
    }

    private func withForm(_ env: AppEnvironment) throws -> WorkbenchAutomation {
        let release = try release(env)
        return WorkbenchAutomation(
            id: release.id, name: release.name, kind: release.kind, asksFirst: true, state: release.state,
            lastRunStatus: release.lastRunStatus, lastRunAt: release.lastRunAt, inputs: [Self.note])
    }

    private func shownForm(_ env: AppEnvironment) -> (StartFormSheetModel, AutomationRunModel)? {
        if case let .startForm(form, .automations(run))? = env.navigation.sheet[.workbench] { (form, run) } else { nil }
    }

    private func sentRuns(_ env: AppEnvironment) -> Int {
        ((try? env.activeSession.store.pendingActions()) ?? []).filter { $0.action.kind == .automationRun }.count
    }

    /// The confirmation's Run sends one run through the writer.
    func testTheConfirmationsRunSendsTheRun() async throws {
        let env = try await demo()
        env.navigation.workbenchPath = [DuoLayoutTests.acme]
        let run = run(env)
        let release = try release(env)

        run.tap(release)
        XCTAssertEqual(run.flow.confirming, release, "it asks first")
        XCTAssertEqual(sentRuns(env), 0)
        run.flow.confirming = nil // the dialog closed before its button's action ran
        run.submit(release, sheet: nil)
        try await poll({ self.sentRuns(env) == 1 }, "the run is sent")
        XCTAssertNil(run.flow.message)
    }

    /// A start form's Run sends through the writer's sheet path: one run, carrying the sheet's values. The demo's
    /// running "Changelog check" (no confirmation, no form) stands in for the replica's record: Run is checked
    /// against it, and a running automation still takes a run.
    func testAFormSheetsRunSendsTheSheet() async throws {
        let env = try await demo()
        env.navigation.workbenchPath = [DuoLayoutTests.acme]
        let run = run(env)
        let changelog = try XCTUnwrap(env.workbenchReplica.snapshot.workbench(DemoSeed.acmeID)?.automations?.first { $0.id == 72 })
        let sheet = StartFormSheetModel(name: changelog.name, fields: changelog.inputs)

        run.submit(changelog, sheet: sheet)
        try await poll({ self.sentRuns(env) == 1 }, "the sheet's run is sent")
        let row = try XCTUnwrap(try env.activeSession.store.pendingActions().first { $0.action.kind == .automationRun })
        XCTAssertEqual(row.entityRecordName, BoardWriter.automationRecordName(72))
        XCTAssertNil(run.flow.message)
    }

    /// A Run on an automation that changed meanwhile waits for its sheet to close, then takes the new route: here the
    /// confirmation the replica's record now asks for. Nothing is sent before it.
    func testARerouteTakesItsRouteOnceTheSheetClosed() async throws {
        let env = try await demo()
        env.navigation.workbenchPath = [DuoLayoutTests.acme]
        let run = run(env)
        let release = try release(env)
        run.tap(try withForm(env))
        let form = try XCTUnwrap(run.flow.form)
        // Presented without a form or a confirmation; the replica's record asks first now.
        let presented = WorkbenchAutomation(id: release.id, name: release.name, kind: release.kind, asksFirst: false, state: .runnable)

        run.submit(presented, sheet: form)
        XCTAssertEqual(run.flow.pendingReroute, release)
        XCTAssertEqual(run.flow.message, StartFormText.changed)
        XCTAssertNil(run.flow.confirming, "the sheet is still up: nothing presents yet")

        env.navigation.dismissSheet(in: .workbench)
        run.closed()
        XCTAssertNil(run.flow.pendingReroute)
        XCTAssertEqual(run.flow.confirming, release, "the new route: the confirmation")
        XCTAssertNil(env.navigation.sheet[.workbench])
        XCTAssertEqual(sentRuns(env), 0)
    }

    /// A form opens on the Workbench tab's host, as the run's own sheet.
    func testAFormTapPresentsTheFormOnTheWorkbenchHost() async throws {
        let env = try await demo()
        env.navigation.workbenchPath = [DuoLayoutTests.acme]
        let run = run(env)

        run.tap(try withForm(env))
        let (form, owner) = try XCTUnwrap(shownForm(env), "the start form is the tab's sheet")
        XCTAssertTrue(form === run.flow.form)
        XCTAssertTrue(owner === run)
    }

    /// C3: the navigation closing the sheet itself (an alert's route, a hub switch) clears the run's form too, so a
    /// later tap or close never presents the old one again.
    func testANavigationDismissalLeavesNoStaleForm() async throws {
        let env = try await demo()
        env.navigation.workbenchPath = [DuoLayoutTests.acme]
        let run = run(env)
        run.tap(try withForm(env))
        XCTAssertNotNil(shownForm(env))

        env.navigation.dismissSheet(in: .workbench)
        XCTAssertNil(run.flow.form, "the form went with its sheet")
        run.closed()
        XCTAssertNil(env.navigation.sheet[.workbench], "nothing presents again on close")
        run.tap(try release(env))
        XCTAssertNil(env.navigation.sheet[.workbench], "nor on the next tap")
        XCTAssertNotNil(run.flow.confirming)
    }

    /// F4: a refused Run's line goes once the workbench closed in `.stack`; coming back makes a new run.
    func testARefusalLineGoesWhenTheWorkbenchCloses() async throws {
        let env = try await demo()
        let navigation = env.navigation
        navigation.workbenchPath = [DuoLayoutTests.acme]
        let first = run(env)
        let gone = WorkbenchAutomation(id: 9_999, name: "Gone", kind: .button, asksFirst: true, state: .runnable)
        first.submit(gone, sheet: nil)
        XCTAssertEqual(first.flow.message, StartFormText.changed)

        navigation.workbenchPath = []
        XCTAssertNil(navigation.automationRuns[DemoSeed.acmeID], "the closed workbench's run went")
        navigation.workbenchPath = [DuoLayoutTests.acme]
        let again = run(env)
        XCTAssertFalse(again === first)
        XCTAssertNil(again.flow.message, "no old refusal on the way back")
    }

    /// A start form closes with the workbench it was opened on (its base no longer stands), and its run goes with
    /// it: nothing of the closed workbench is presented again on the way back.
    func testClosingTheWorkbenchClosesItsFormAndItsRun() async throws {
        let env = try await demo()
        let navigation = env.navigation
        navigation.workbenchPath = [DuoLayoutTests.acme]
        let run = run(env)
        run.tap(try withForm(env))
        XCTAssertNotNil(shownForm(env))

        navigation.workbenchPath = []
        XCTAssertNil(navigation.sheet[.workbench], "the form closed with its workbench")
        XCTAssertNil(run.flow.form)
        XCTAssertNil(navigation.automationRuns[DemoSeed.acmeID], "and its run went")
        navigation.workbenchPath = [DuoLayoutTests.acme]
        XCTAssertFalse(self.run(env) === run)
        XCTAssertNil(navigation.sheet[.workbench])
    }

    /// C2: a route move replaces the active hub's session under the same id; the runs read and wrote through the
    /// closed one, so they go, and a form one of them had up closes with them. Another hub's session leaves them.
    func testARouteMoveGivesAFreshRun() async throws {
        let env = try await demo()
        let navigation = env.navigation
        navigation.workbenchPath = [DuoLayoutTests.acme]
        let first = run(env)
        first.tap(try withForm(env))
        XCTAssertNotNil(shownForm(env))

        env.add(try session(hubID: "another-hub"))
        XCTAssertTrue(navigation.automationRuns[DemoSeed.acmeID] === first, "another hub's session leaves the runs")
        XCTAssertNotNil(shownForm(env))

        env.add(env.activeSession)
        XCTAssertTrue(navigation.automationRuns[DemoSeed.acmeID] === first, "the same session again is no move")

        env.add(try session(hubID: DemoSeed.primary.hubID))
        XCTAssertNil(navigation.automationRuns[DemoSeed.acmeID], "the moved hub's runs went")
        XCTAssertNil(navigation.sheet[.workbench], "with the form one of them had up")
        XCTAssertNil(first.flow.form)
    }

    private func session(hubID: String) throws -> HubSession {
        let session = try HubSession(
            transport: InMemoryCloudTransport(),
            replicaPath: try makeReplicaPath(),
            backend: .inMemoryDemo,
            hubID: hubID,
            defaults: try makeDefaults(),
            recordingsDirectory: try makeRecordingsDirectory(),
            makeRecorder: nil
        )
        addTeardownBlock { @MainActor in session.stop() }
        return session
    }
}
