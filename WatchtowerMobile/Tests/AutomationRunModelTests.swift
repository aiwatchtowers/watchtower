import SwiftUI
import UIKit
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

    /// `asksFirst`: "Stamp" asks before it runs. `holdsStamp` false: the workbench with that recipe deleted and
    /// another one left, so it keeps its Automations segment (a workbench without automations shows none).
    private static func forms(inputs: [[String: Any]], asksFirst: Bool = false, holdsStamp: Bool = true) throws -> CloudRecord {
        let stamp: [String: Any] = [
            "id": stampID, "name": "Stamp", "kind": "button", "asks_first": asksFirst, "state": "runnable", "inputs": inputs
        ]
        let other: [String: Any] = ["id": stampID + 1, "name": "Seal", "kind": "button", "asks_first": false, "state": "runnable"]
        let json = DemoSeed.JSON.workbench(formsID, ["name": "Forms", "automations": holdsStamp ? [stamp] : [other]])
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

    // MARK: - The Run confirmation on the Workbench tab's host (#1538)

    /// The Workbench tab's host alone, as `RootTabView` puts it above the tab's columns, with the acme workbench
    /// open and its run made as the segment makes it.
    private func confirmationHost(
        _ root: AppRoot, workbench: Int64 = DemoSeed.acmeID
    ) -> (host: HostedStack, run: AutomationRunModel) {
        let host = HostedStack(Color.clear.tabSheetHost(.workbench), env: root.env, linking: root.linking, size: DuoLayoutTests.phone)
        root.env.navigation.tab = .workbench
        root.env.navigation.workbenchPath = [.workbench(WorkbenchRoute(id: workbench))]
        root.env.navigation.workbenchSegments[workbench] = .automations
        return (host, run(root.env, workbench: workbench))
    }

    /// The confirmation presented over the hosted window, if one is.
    static func confirmation(in host: HostedStack) -> UIAlertController? {
        DuoFoldStateTests.presented(host).lazy.compactMap { $0 as? UIAlertController }.first
    }

    /// Whether the Run confirmation of `automation` is presented over the window.
    static func confirmationShown(_ automation: WorkbenchAutomation, _ host: HostedStack) -> Bool {
        confirmation(in: host)?.title == AutomationRunText.confirmTitle(automation.name)
    }

    /// Presses the presented confirmation's button titled `title` as a tap does: the alert is dismissed and the
    /// action's handler runs. `UIAlertAction` offers no way to run its handler, so the test reads it by key.
    static func press(_ title: String, in host: HostedStack, line: UInt = #line) throws {
        let alert = try XCTUnwrap(confirmation(in: host), "a confirmation is presented", line: line)
        let action = try XCTUnwrap(alert.actions.first { $0.title == title }, "its \(title) button", line: line)
        // A missing key would raise in `value(forKey:)` and take the test process down.
        guard action.responds(to: NSSelectorFromString("handler")) else {
            return XCTFail("UIAlertAction no longer holds its handler under this key", line: line)
        }
        typealias Handler = @convention(block) (UIAlertAction) -> Void
        let block = try XCTUnwrap(action.value(forKey: "handler"), "the button's handler", line: line)
        let handler = unsafeBitCast(block as AnyObject, to: Handler.self)
        alert.dismiss(animated: false) { handler(action) }
    }

    /// The fewest rounds `hold` turns, each of `HostedStack.pump`'s turns: a loaded runner still looks many times.
    private static let holdRounds = 20

    /// Turns the run loop for `seconds` and at least `holdRounds` rounds, checking `holds` before every turn; fails
    /// with `message` (read at that moment) and returns false at the first turn it does not. For what must not
    /// happen later (a second run, a dialog a rebuild closes), which has no condition to wait on.
    @discardableResult
    static func hold(
        _ host: HostedStack,
        for seconds: TimeInterval = 0.5,
        _ message: @autoclosure () -> String = "it did not hold",
        file: StaticString = #filePath,
        line: UInt = #line,
        _ holds: () -> Bool
    ) async -> Bool {
        let until = Date().addingTimeInterval(seconds)
        var rounds = 0
        while Date() < until || rounds < holdRounds {
            if host.pump(until: { !holds() }) {
                XCTFail(message(), file: file, line: line)
                return false
            }
            RunLoop.main.run(mode: .default, before: Date().addingTimeInterval(0.01))
            await Task.yield()
            rounds += 1
        }
        return true
    }

    /// A tap that asks first presents the confirmation on the tab's host; its Run closes it and sends one run, and
    /// neither the close nor a fold after it (the whole tab, whose columns the fold builds again) sends another or
    /// asks again.
    func testTheHostsConfirmationRunSendsOneRun() async throws {
        let root = try await WorkbenchHostedDemo.root(self)
        let host = HostedStack(RootTabView(), env: root.env, linking: root.linking, size: DuoLayoutTests.phone)
        defer { host.close() }
        let navigation = root.env.navigation
        navigation.tab = .workbench
        navigation.workbenchSegments[DemoSeed.acmeID] = .automations
        navigation.workbenchPath = [DuoLayoutTests.acme]
        try await DuoLayoutTests.turn(host, "the Automations segment shows") { navigation.automationRuns[DemoSeed.acmeID] != nil }
        let run = try XCTUnwrap(navigation.automationRuns[DemoSeed.acmeID])
        let release = try release(root.env)
        var most = 0
        let sent = { () -> Int in
            most = max(most, self.sentRuns(root.env))
            return most
        }

        run.tap(release)
        XCTAssertTrue(navigation.confirmingRun === run, "the host is told which run asks")
        try await DuoLayoutTests.turn(host, "the confirmation on the host") { Self.confirmationShown(release, host) }
        XCTAssertEqual(Self.confirmation(in: host)?.actions.map(\.title), [AutomationRunText.run, "Cancel"])
        await Self.hold(host) { sent() == 0 && Self.confirmationShown(release, host) }
        XCTAssertEqual(sent(), 0, "nothing runs until Run")

        try Self.press(AutomationRunText.run, in: host)
        try await DuoLayoutTests.turn(host, "the run is sent and the dialog closed") {
            sent() == 1 && run.flow.confirming == nil && Self.confirmation(in: host) == nil
        }
        host.resize(to: DuoLayoutTests.inner)
        try await DuoLayoutTests.turn(host, "two columns") {
            navigation.columnMode == .columns && DuoLayoutTests.detailStack(host) != nil
        }
        XCTAssertTrue(navigation.automationRuns[DemoSeed.acmeID] === run, "the same run after the fold")
        await Self.hold(host) { sent() == 1 && run.flow.confirming == nil && Self.confirmation(in: host) == nil }
        XCTAssertEqual(sent(), 1, "one run, and no second one")
        XCTAssertNil(run.flow.message)
    }

    /// The dialog's Run on a recipe that gained a start form meanwhile: the dialog closes, then the form opens on
    /// the same host, saying why, and nothing is sent. The dialog and the sheet are the one host's, so the sheet
    /// must really present after the dialog's dismissal, not only be set.
    func testARerouteFromTheHostsConfirmationOpensTheForm() async throws {
        let (root, publish) = try await WorkbenchHostedDemo.publishing(self, extra: [try Self.forms(inputs: [], asksFirst: true)])
        let (host, run) = confirmationHost(root, workbench: Self.formsID)
        defer { host.close() }
        let stamp = try formStamp(root.env)

        run.tap(stamp)
        try await DuoLayoutTests.turn(host, "the confirmation on the host") { Self.confirmationShown(stamp, host) }
        try await publish([try Self.forms(inputs: [Self.noteJSON], asksFirst: true)])
        try await poll({ (try? self.formStamp(root.env).inputs.count) == 1 }, "the replica holds the form")

        try Self.press(AutomationRunText.run, in: host)
        try await DuoLayoutTests.turn(host, "the form is presented in the dialog's place") {
            guard let form = self.shownForm(root.env)?.0, form === run.flow.form else { return false }
            let presented = DuoFoldStateTests.presented(host)
            return presented.count == 1 && !(presented[0] is UIAlertController)
        }
        XCTAssertEqual(shownForm(root.env)?.0.fields.map(\.key), ["note"])
        XCTAssertEqual(shownForm(root.env)?.0.notice, StartFormText.changed)
        XCTAssertNil(run.flow.confirming)
        XCTAssertNil(run.flow.pendingReroute)
        await Self.hold(host) { self.sentRuns(root.env) == 0 && DuoFoldStateTests.presented(host).count == 1 }
        XCTAssertEqual(sentRuns(root.env), 0)
    }

    /// Cancel closes the confirmation and sends nothing; the next tap asks again.
    func testCancellingTheHostsConfirmationSendsNothing() async throws {
        let root = try await WorkbenchHostedDemo.root(self)
        let (host, run) = confirmationHost(root)
        defer { host.close() }
        let release = try release(root.env)

        run.tap(release)
        try await DuoLayoutTests.turn(host, "the confirmation on the host") { Self.confirmationShown(release, host) }
        try Self.press("Cancel", in: host)
        try await DuoLayoutTests.turn(host, "the dialog closed") {
            run.flow.confirming == nil && Self.confirmation(in: host) == nil
        }
        await Self.hold(host) { self.sentRuns(root.env) == 0 && Self.confirmation(in: host) == nil }
        XCTAssertEqual(sentRuns(root.env), 0)

        run.tap(release)
        try await DuoLayoutTests.turn(host, "the next tap asks again") { Self.confirmationShown(release, host) }
        XCTAssertEqual(sentRuns(root.env), 0)
    }

    /// The host's confirmation closes when its segment is left and when its workbench is closed, which drops the
    /// run; nothing runs, and nothing is presented when Automations shows again.
    func testTheHostsConfirmationClosesWithItsSegmentAndItsWorkbench() async throws {
        let root = try await WorkbenchHostedDemo.root(self)
        let (host, run) = confirmationHost(root)
        defer { host.close() }
        let navigation = root.env.navigation
        let release = try release(root.env)

        run.tap(release)
        try await DuoLayoutTests.turn(host, "the confirmation on the host") { Self.confirmationShown(release, host) }
        navigation.workbenchSegments[DemoSeed.acmeID] = .board
        try await DuoLayoutTests.turn(host, "the segment switch closed it") { Self.confirmation(in: host) == nil }
        XCTAssertNil(run.flow.confirming)
        navigation.workbenchSegments[DemoSeed.acmeID] = .automations
        await Self.hold(host) { Self.confirmation(in: host) == nil }

        run.tap(release)
        try await DuoLayoutTests.turn(host, "the confirmation again") { Self.confirmationShown(release, host) }
        navigation.workbenchPath = []
        XCTAssertNil(navigation.confirmingRun, "the dropped run is no longer the host's")
        try await DuoLayoutTests.turn(host, "closing the workbench closed it") { Self.confirmation(in: host) == nil }
        navigation.workbenchPath = [DuoLayoutTests.acme]
        navigation.workbenchSegments[DemoSeed.acmeID] = .automations
        XCTAssertFalse(self.run(root.env) === run)
        await Self.hold(host) { Self.confirmation(in: host) == nil }
        XCTAssertEqual(sentRuns(root.env), 0)
    }

    /// An automation deleted on the tower while its confirmation is up: the dialog's Run sends nothing and says why.
    func testARunOnAnAutomationDeletedUnderItsConfirmationSendsNothing() async throws {
        let (root, publish) = try await WorkbenchHostedDemo.publishing(self, extra: [try Self.forms(inputs: [], asksFirst: true)])
        let (host, run) = confirmationHost(root, workbench: Self.formsID)
        defer { host.close() }
        let stamp = try formStamp(root.env)

        run.tap(stamp)
        try await DuoLayoutTests.turn(host, "the confirmation on the host") { Self.confirmationShown(stamp, host) }
        try await publish([try Self.forms(inputs: [], holdsStamp: false)])
        let held = { root.env.workbenchReplica.snapshot.workbench(Self.formsID)?.automations ?? [] }
        try await poll({ !held().contains { $0.id == Self.stampID } }, "the recipe left the replica")
        XCTAssertEqual(held().count, 1, "the segment stays")
        await Self.hold(host) { self.sentRuns(root.env) == 0 }
        XCTAssertEqual(sentRuns(root.env), 0, "a deletion runs nothing")

        XCTAssertTrue(Self.confirmationShown(stamp, host), "the dialog stays for the owner to answer")
        try Self.press(AutomationRunText.run, in: host)
        try await DuoLayoutTests.turn(host, "the dialog closed") { run.flow.confirming == nil && Self.confirmation(in: host) == nil }
        XCTAssertEqual(run.flow.message, StartFormText.changed)
        await Self.hold(host) { self.sentRuns(root.env) == 0 }
        XCTAssertEqual(sentRuns(root.env), 0)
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
