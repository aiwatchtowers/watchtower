import SwiftUI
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

    private func run(_ env: AppEnvironment, workbench: Int64 = DemoSeed.acmeID) -> AutomationRunModel {
        WorkbenchAutomationsView.run(workbench, replica: env.workbenchReplica, writer: env.boardWriter, env: env)
    }

    /// A workbench the demo Mac holds besides the seed: "Forms", with one recipe ("Stamp") that has a start form
    /// (`inputs`, as the Mac sends it) and no confirmation.
    private static let formsID: Int64 = 98
    private static let stampID: Int64 = 81
    private static let noteJSON: [String: Any] = ["key": "note", "label": "Note", "type": "text"]

    private static func forms(inputs: [[String: Any]]) throws -> CloudRecord {
        let stamp: [String: Any] = ["id": stampID, "name": "Stamp", "kind": "button", "asks_first": false, "state": "runnable", "inputs": inputs]
        let json = DemoSeed.JSON.workbench(formsID, ["name": "Forms", "automations": [stamp]])
        return try DemoSeed.record(kind: .workbench, id: formsID, json: json, modifiedAt: Date())
    }

    /// "Stamp" as the replica holds it.
    private func formStamp(_ env: AppEnvironment) throws -> WorkbenchAutomation {
        try XCTUnwrap(env.workbenchReplica.snapshot.workbench(Self.formsID)?.automations?.first { $0.id == Self.stampID })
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

    /// A start form's Run sends through the writer's sheet path: one run, carrying the values filled in the sheet.
    /// The hub's "Forms" workbench holds a recipe with a form and no confirmation.
    func testAFormSheetsRunSendsTheSheet() async throws {
        let env = try await WorkbenchHostedDemo.root(self, extra: [try Self.forms(inputs: [Self.noteJSON])]).env
        env.navigation.workbenchPath = [.workbench(WorkbenchRoute(id: Self.formsID))]
        let run = run(env, workbench: Self.formsID)
        let stamp = try formStamp(env)
        XCTAssertEqual(stamp.inputs, [Self.note])
        run.tap(stamp)
        let sheet = try XCTUnwrap(run.flow.form, "its form opens")
        sheet.setText("Ship v2", for: "note")

        run.submit(try XCTUnwrap(run.flow.formAutomation), sheet: sheet)
        try await poll({ self.sentRuns(env) == 1 }, "the sheet's run is sent")
        let row = try XCTUnwrap(try env.activeSession.store.pendingActions().first { $0.action.kind == .automationRun })
        XCTAssertEqual(row.entityRecordName, BoardWriter.automationRecordName(Self.stampID))
        let params = try AutomationRunParams(wireParams: row.action.params)
        XCTAssertEqual(params.input, ["note": .string("Ship v2")], "the sheet's values go with the run")
        XCTAssertTrue(params.confirmed)
        XCTAssertNil(run.flow.message)
    }

    /// A Run on a form whose recipe changed meanwhile waits for its sheet to close, then opens the new form, saying
    /// why. The sheet closes from the UIKit side, as a swipe closes it: the host's dismissal sends the run its close.
    /// Nothing is sent.
    func testARerouteTakesItsRouteOnceTheSheetClosed() async throws {
        let (root, publish) = try await WorkbenchHostedDemo.publishing(self, extra: [try Self.forms(inputs: [Self.noteJSON])])
        let env = root.env
        let host = HostedStack(Color.clear.tabSheetHost(.workbench), env: env, linking: root.linking, size: DuoLayoutTests.phone)
        defer { host.close() }
        env.navigation.tab = .workbench
        env.navigation.workbenchPath = [.workbench(WorkbenchRoute(id: Self.formsID))]
        let run = run(env, workbench: Self.formsID)
        run.tap(try formStamp(env))
        let form = try XCTUnwrap(run.flow.form)
        try await DuoLayoutTests.turn(host, "the form is up") { host.window.rootViewController?.presentedViewController != nil }

        let place = ["key": "place", "label": "Place", "type": "text"]
        try await publish([try Self.forms(inputs: [Self.noteJSON, place])])
        try await poll({ (try? self.formStamp(env).inputs.count) == 2 }, "the replica holds the changed form")
        run.submit(try XCTUnwrap(run.flow.formAutomation), sheet: form)
        XCTAssertNotNil(run.flow.pendingReroute)
        XCTAssertEqual(run.flow.message, StartFormText.changed)
        XCTAssertTrue(shownForm(env)?.0 === form, "the sheet is still up: nothing presents yet")

        host.window.rootViewController?.dismiss(animated: false)
        try await DuoLayoutTests.turn(host, "the new form presents") {
            if let shown = shownForm(env)?.0 { shown !== form } else { false }
        }
        let shown = try XCTUnwrap(shownForm(env)?.0)
        XCTAssertEqual(shown.fields.map(\.key), ["note", "place"], "the form as the recipe holds it now")
        XCTAssertEqual(shown.notice, StartFormText.changed)
        XCTAssertNil(run.flow.pendingReroute)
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
