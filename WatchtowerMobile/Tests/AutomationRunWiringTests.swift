import WatchtowerKit
@testable import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// Running a workbench automation from the phone (ask #692): the rows over
/// the demo workbench, Run through a real outbox, the Mac's refusal and the
/// start-sessions grant.
@MainActor
final class AutomationRunWiringTests: XCTestCase {
    private let now = Date()

    private func grant(startSessions: Bool) -> DeviceGrant {
        DeviceGrant(
            deviceID: DemoSeed.device.deviceID, hubID: "hub", name: "Phone", scope: DemoSeed.device.scope, linked: true,
            typingAllowed: startSessions, startSessionsAllowed: startSessions
        )
    }

    private func model(
        _ snapshot: WorkbenchReplicaSnapshot, startSessions: Bool = true, inFlight: Set<String> = []
    ) -> WorkbenchAutomationsModel {
        WorkbenchAutomationsModel(
            workbenchID: DemoSeed.acmeID, snapshot: snapshot, grant: grant(startSessions: startSessions),
            inFlight: inFlight, now: now
        )
    }

    func testRowsFollowTheMacsState() throws {
        let rows = model(try demoSnapshot(now: now)).rows

        XCTAssertEqual(rows.map(\.automation.name), ["Release notes", "Changelog check", "Nightly triage"])
        XCTAssertEqual(rows.map(\.action), [.run, .running, .unavailable("Confirm on the tower")])
        XCTAssertEqual(rows[0].meta.map(\.text).prefix(2), ["Button", "asks first"])
        XCTAssertTrue(rows[0].meta.last?.text.hasPrefix("Succeeded") == true)
        XCTAssertEqual(rows[2].meta.last?.tone, .red)
    }

    func testWithoutTheStartGrantNothingRuns() throws {
        let model = model(try demoSnapshot(now: now), startSessions: false)

        XCTAssertEqual(model.notAllowed, AutomationRunText.notAllowed(.mac))
        XCTAssertEqual(model.rows[0].action, .unavailable("Not allowed"))
    }

    func testAWorkbenchWithoutAutomationsHasNoRows() throws {
        let rows = WorkbenchAutomationsModel(
            workbenchID: DemoSeed.notesID, snapshot: try demoSnapshot(now: now), grant: grant(startSessions: true),
            inFlight: [], now: now
        ).rows
        XCTAssertTrue(rows.isEmpty)
    }

    func testRunSendsOneActionAndARefusalOffersDismiss() async throws {
        let store = try TestPhone.replica()
        let outbox = ActionOutbox(transport: try TestPhone.transport(), store: store, deviceID: DemoSeed.device.deviceID)
        let writer = BoardWriter.sending(through: outbox, store: store)
        let release = try XCTUnwrap(try demoSnapshot(now: now).workbench(DemoSeed.acmeID)?.automations?.first)

        let sent = try await writer.runAutomation(release, workbenchID: DemoSeed.acmeID, confirmed: true)
        XCTAssertTrue(sent)

        let row = try XCTUnwrap(store.pendingActions().first)
        XCTAssertEqual(row.action.kind, .automationRun)
        XCTAssertEqual(row.action.entityID, "71")
        XCTAssertEqual(try AutomationRunParams(wireParams: row.action.params), AutomationRunParams(workbenchID: DemoSeed.acmeID, confirmed: true))
        var snapshot = try demoSnapshot(now: now)
        snapshot.pending = try store.pendingActions()
        guard case .sending = model(snapshot).rows[0].action else { return XCTFail("a pending run shows its progress") }

        var echo = row.action
        echo.status = .failed
        echo.reason = .conflict
        echo.errorMessage = "Confirm this automation on your tower first"
        try await outbox.applyEcho(echo)
        snapshot.pending = try store.pendingActions()
        let failed = try XCTUnwrap(model(snapshot).rows[0].failure)
        XCTAssertEqual(failed.message, "Confirm this automation on your tower first")
        XCTAssertEqual(model(snapshot).rows[0].action, .run, "a refused run can be sent again")

        try writer.dismissRun(failed)
        XCTAssertTrue(try store.pendingActions().isEmpty)
    }

    func testANewRunClearsTheOlderRefusal() async throws {
        let store = try TestPhone.replica()
        let outbox = ActionOutbox(transport: try TestPhone.transport(), store: store, deviceID: DemoSeed.device.deviceID)
        let writer = BoardWriter.sending(through: outbox, store: store)
        let release = try XCTUnwrap(try demoSnapshot(now: now).workbench(DemoSeed.acmeID)?.automations?.first)
        try await writer.runAutomation(release, workbenchID: DemoSeed.acmeID)
        var echo = try XCTUnwrap(store.pendingActions().first).action
        echo.status = .failed
        echo.reason = .writeFailed
        try await outbox.applyEcho(echo)

        try await writer.runAutomation(release, workbenchID: DemoSeed.acmeID)

        let rows = try store.pendingActions()
        XCTAssertEqual(rows.count, 1)
        XCTAssertEqual(rows.first?.state, .pending)
    }

    /// #2576: the applied echo removes the run's row before the workbench slice shows the run; the run's overlay
    /// keeps the row on Running (not Run again) until the slice shows it running or a newer last run.
    func testAnAppliedRunShowsRunningUntilTheSliceShowsIt() async throws {
        let store = try TestPhone.replica()
        let outbox = ActionOutbox(transport: try TestPhone.transport(), store: store, deviceID: DemoSeed.device.deviceID)
        let book = OverlayBook(hubID: "hub-a")
        let writer = BoardWriter.sending(through: outbox, store: store, overlays: book) { self.now }
        var snapshot = try demoSnapshot(now: now)
        let release = try XCTUnwrap(snapshot.workbench(DemoSeed.acmeID)?.automations?.first)
        XCTAssertEqual(release.state, .runnable)
        try await writer.runAutomation(release, workbenchID: DemoSeed.acmeID, confirmed: true)

        var echo = try XCTUnwrap(store.pendingActions().first).action
        echo.status = .applied
        echo.result = ["run_id": .integer(5), "coalesced": .bool(false)]
        try await outbox.applyEcho(echo)
        book.receiveEcho(echo, now: now.addingTimeInterval(1))
        snapshot.pending = try store.pendingActions()
        XCTAssertTrue(snapshot.pending.isEmpty, "applied removed the row")

        let applied = snapshot.applying(book.reconcile(with: snapshot, now: now.addingTimeInterval(1)))
        XCTAssertEqual(model(applied).rows[0].action, .running)

        // The slice shows the run: the overlay goes and the Mac's state decides.
        var ran = snapshot
        ran.workbenches = try ran.workbenches.map { workbench in
            guard workbench.id == DemoSeed.acmeID else { return workbench }
            return try ranRelease(at: now.addingTimeInterval(5))
        }
        let caughtUp = ran.applying(book.reconcile(with: ran, now: now.addingTimeInterval(6)))
        XCTAssertTrue(caughtUp.overlays.isEmpty)
        XCTAssertEqual(model(caughtUp).rows[0].action, .run)
    }

    /// Review #2576: before the echo the run is on its way (Sending, not Running); a slice that already shows the
    /// run (running, or a newer last run) clears the overlay before the echo; an unchanged record keeps it, and
    /// the echo turns it to Running.
    func testARunsOverlayFollowsTheSliceAndOnlyTheEchoReadsRunning() throws {
        let snapshot = try demoSnapshot(now: now)
        let release = try XCTUnwrap(snapshot.workbench(DemoSeed.acmeID)?.automations?.first)
        func runBook() -> OverlayBook {
            let book = OverlayBook(hubID: "hub-a")
            book.add(book.overlay(
                actionID: "r1", entityID: release.id,
                expected: .automationRun(workbenchID: DemoSeed.acmeID, lastRunAt: release.lastRunAt), createdAt: now))
            return book
        }

        let unchanged = runBook()
        let sent = snapshot.applying(unchanged.reconcile(with: snapshot, now: now))
        XCTAssertEqual(model(sent).rows[0].action, .sending(BoardWriteText.waitingForMac), "the demo has no heartbeat")
        unchanged.receiveEcho(appliedEcho("r1"), now: now.addingTimeInterval(1))
        XCTAssertEqual(model(snapshot.applying(unchanged.reconcile(with: snapshot, now: now.addingTimeInterval(2)))).rows[0].action, .running)

        for shown in [try workbench(release: ["state": "running"]), try workbench(release: ["last_run_at": DemoSeed.JSON.stamp(now)])] {
            let book = runBook()
            var caughtUp = snapshot
            caughtUp.workbenches = caughtUp.workbenches.map { $0.id == DemoSeed.acmeID ? shown : $0 }
            XCTAssertTrue(book.reconcile(with: caughtUp, now: now.addingTimeInterval(1)).isEmpty, "the slice shows the run")
        }
    }

    /// #2583: a run the hub answered (`held` with no reason — past its deadline, #2572, or ahead of a gap — or
    /// `received`) reads Received by your tower, not Sending…, until its own echo; Sending… stays only until that
    /// first answer.
    func testAnAnsweredRunReadsReceivedByYourTowerUntilItsResult() throws {
        var snapshot = try demoSnapshot(now: now)
        let release = try XCTUnwrap(snapshot.workbench(DemoSeed.acmeID)?.automations?.first)
        let book = OverlayBook(hubID: "hub-a")
        book.add(book.overlay(
            actionID: "r1", entityID: release.id,
            expected: .automationRun(workbenchID: DemoSeed.acmeID, lastRunAt: release.lastRunAt), createdAt: now))
        func action(_ rows: [PendingAction], inFlight: Set<String> = []) -> WorkbenchAutomationsModel.Row.Action {
            snapshot.pending = rows
            return model(snapshot.applying(book.reconcile(with: snapshot, now: now.addingTimeInterval(2))), inFlight: inFlight).rows[0].action
        }
        let received = WorkbenchAutomationsModel.Row.Action.sending(AutomationRunText.receivedByTower)

        XCTAssertEqual(action([runRow()]), .sending(BoardWriteText.waitingForMac), "no answer yet: the demo has no heartbeat")
        XCTAssertEqual(action([runRow(answeredAt: now)]), received, "a reason-less held")
        XCTAssertEqual(action([runRow(echoStatus: .received)]), received)
        XCTAssertEqual(
            action([runRow(answeredAt: now)], inFlight: [BoardWriter.key(.automationRun, BoardWriter.automationRecordName(release.id))]),
            .sending(BoardWriteText.waitingForMac), "a new send is on its way"
        )

        // The final echo replaces it as before: applied reads Running until the slice shows the run…
        book.receiveEcho(appliedEcho("r1"), now: now.addingTimeInterval(1))
        XCTAssertEqual(action([]), .running)

        // …and a refusal offers Run again with its message.
        snapshot.pending = [runRow(state: .failed)]
        let refused = model(snapshot).rows[0]
        XCTAssertEqual(refused.action, .run)
        XCTAssertEqual(refused.failure?.message, AutomationRunText.runFailed)
    }

    /// The run is sent with the automation as the replica holds it at the send, not as a confirmation captured it.
    func testTheRunIsSentWithTheCurrentRecord() throws {
        var snapshot = try demoSnapshot(now: now)
        let opened = try XCTUnwrap(snapshot.workbench(DemoSeed.acmeID)?.automations?.first)
        let newer = try ranRelease(at: now)
        snapshot.workbenches = snapshot.workbenches.map { $0.id == DemoSeed.acmeID ? newer : $0 }
        let current = try XCTUnwrap(WorkbenchAutomationsModel.lookup(opened, workbenchID: DemoSeed.acmeID, in: snapshot))
        XCTAssertEqual(current.lastRunAt, newer.automations?.first?.lastRunAt)
        XCTAssertNotEqual(current.lastRunAt, opened.lastRunAt)
    }

    // MARK: - Start form (#2683)

    private static let project = StartFormField(key: "project", label: "Project", type: .select, options: ["OPS", "WT"],
                                                defaultValue: .string("WT"), required: true)

    /// Release notes (asks first) as the slice sends it with a start form.
    private func releaseWithForm(asksFirst: Bool = true) throws -> WorkbenchAutomation {
        let release = try XCTUnwrap(try demoSnapshot(now: now).workbench(DemoSeed.acmeID)?.automations?.first)
        return WorkbenchAutomation(id: release.id, name: release.name, kind: release.kind, asksFirst: asksFirst, state: release.state,
                                   lastRunStatus: release.lastRunStatus, lastRunAt: release.lastRunAt, inputs: [Self.project])
    }

    private func sendingWriter() throws -> (BoardWriter, ReplicaStore, ActionOutbox) {
        let store = try TestPhone.replica()
        let outbox = ActionOutbox(transport: try TestPhone.transport(), store: store, deviceID: DemoSeed.device.deviceID)
        return (BoardWriter.sending(through: outbox, store: store), store, outbox)
    }

    /// A recipe with a form opens the sheet; Run sends the sheet's values as `input`.
    func testInputsRecipeOpensSheetAndSendsInput() async throws {
        let automation = try releaseWithForm(asksFirst: false)
        XCTAssertEqual(StartFormRoute(automation), .form([Self.project]))
        let sheet = StartFormSheetModel(name: automation.name, fields: automation.inputs)
        XCTAssertEqual(sheet.input, ["project": .string("WT")], "a new sheet opens with the defaults (D10)")
        sheet.select(0, for: "project")

        let (writer, store, _) = try sendingWriter()
        try await writer.runAutomation(automation, workbenchID: DemoSeed.acmeID, sheet: sheet)

        let row = try XCTUnwrap(store.pendingActions().first)
        XCTAssertEqual(row.action.kind, .automationRun)
        XCTAssertEqual(row.action.params["input"], .object(["project": .string("OPS")]))
        XCTAssertEqual(try AutomationRunParams(wireParams: row.action.params),
                       AutomationRunParams(workbenchID: DemoSeed.acmeID, confirmed: true, input: ["project": .string("OPS")]))
    }

    /// A `confirm: true` recipe with a form asks nothing before the sheet: the sheet is the confirmation, and its
    /// Run sends `confirmed: true` with the values.
    func testConfirmRecipeWithInputsSheetIsTheConfirmation() async throws {
        let automation = try releaseWithForm(asksFirst: true)
        XCTAssertEqual(StartFormRoute(automation), .form([Self.project]), "no confirmation dialog")
        let sheet = StartFormSheetModel(name: automation.name, fields: automation.inputs)

        let (writer, store, _) = try sendingWriter()
        try await writer.runAutomation(automation, workbenchID: DemoSeed.acmeID, sheet: sheet)

        let params = try XCTUnwrap(store.pendingActions().first).action.params
        XCTAssertEqual(params["confirmed"], .bool(true))
        XCTAssertEqual(params["input"], .object(["project": .string("WT")]))
    }

    /// The automation changed on the tower while its confirmation or sheet was up: unchanged it sends; a form
    /// added, changed or dropped (or `confirm` switched) takes the new route; no longer runnable is refused.
    func testSubmitReroutesAChangedAutomation() throws {
        let presented = try releaseWithForm(asksFirst: true)
        func changed(state: WorkbenchAutomation.State = .runnable, asksFirst: Bool = true, inputs: [StartFormField]) -> WorkbenchAutomation {
            WorkbenchAutomation(id: presented.id, name: presented.name, kind: presented.kind, asksFirst: asksFirst, state: state,
                                lastRunAt: presented.lastRunAt, inputs: inputs)
        }
        let newForm = [StartFormField(key: "project", label: "Project", type: .select, options: ["WT"], defaultValue: .string("WT"))]
        XCTAssertEqual(WorkbenchAutomationsModel.submit(presented: presented, current: presented), .send(presented))
        XCTAssertEqual(WorkbenchAutomationsModel.submit(presented: presented, current: changed(state: .running, inputs: [Self.project])),
                       .send(changed(state: .running, inputs: [Self.project])), "a run that started meanwhile")
        XCTAssertEqual(WorkbenchAutomationsModel.submit(presented: presented, current: changed(inputs: newForm)), .reroute(changed(inputs: newForm)))
        // A form that now arrives empty (dropped, or clipped by the hub's budget on a running row) never runs
        // without its values; nor does an automation that left the workbench.
        XCTAssertEqual(WorkbenchAutomationsModel.submit(presented: presented, current: changed(inputs: [])), .refuse(StartFormText.changed))
        XCTAssertEqual(WorkbenchAutomationsModel.submit(presented: presented, current: changed(state: .running, inputs: [])),
                       .refuse(StartFormText.changed))
        XCTAssertEqual(WorkbenchAutomationsModel.submit(presented: presented, current: nil), .refuse(StartFormText.changed))
        // A form this build can no longer read says what helps (round 3), before the empty-form guard.
        let unreadable = WorkbenchAutomation(id: presented.id, name: presented.name, kind: presented.kind, asksFirst: true,
                                             state: .runnable, inputsUnreadable: true)
        XCTAssertEqual(WorkbenchAutomationsModel.submit(presented: presented, current: unreadable), .refuse(StartFormText.unreadable))
        // An option swapped for its NFD twin reads equal to Swift's String == but is another form to Go.
        let nfc = [StartFormField(key: "place", label: "Place", type: .select, options: ["Caf\u{E9}"])]
        let nfd = [StartFormField(key: "place", label: "Place", type: .select, options: ["Cafe\u{301}"])]
        XCTAssertNotEqual(nfc, nfd, "the fields compare bytes")
        XCTAssertEqual(WorkbenchAutomationsModel.submit(presented: changed(inputs: nfc), current: changed(inputs: nfd)),
                       .reroute(changed(inputs: nfd)))
        XCTAssertEqual(WorkbenchAutomationsModel.submit(presented: presented, current: changed(asksFirst: false, inputs: [Self.project])),
                       .reroute(changed(asksFirst: false, inputs: [Self.project])))
        for state: WorkbenchAutomation.State in [.disabled, .needsConfirmation, .parseError, .formOnMac] {
            XCTAssertEqual(WorkbenchAutomationsModel.submit(presented: presented, current: changed(state: state, inputs: [Self.project])),
                           .refuse(StartFormText.changed), state.rawValue)
        }
        // The confirmation of a recipe without a form whose form appeared meanwhile reopens as the sheet.
        let plain = try XCTUnwrap(try demoSnapshot(now: now).workbench(DemoSeed.acmeID)?.automations?.first)
        guard case let .reroute(rerouted) = WorkbenchAutomationsModel.submit(presented: plain, current: presented) else {
            return XCTFail("a new form reroutes")
        }
        XCTAssertEqual(StartFormRoute(rerouted), .form([Self.project]))
    }

    /// Review round 2: the sheet's Run on an automation whose form changed must not present the new sheet while
    /// the old one is still closing (its dismissal would clear it): the re-route waits for the dismissal, then the
    /// new sheet is up, saying the automation changed (round 3).
    func testRerouteFromTheSheetPresentsAfterTheDismissal() throws {
        let presented = try releaseWithForm(asksFirst: true)
        let newForm = [StartFormField(key: "region", label: "Region", type: .select, options: ["EU"], defaultValue: .string("EU"))]
        let current = WorkbenchAutomation(id: presented.id, name: presented.name, kind: presented.kind, asksFirst: true,
                                          state: .runnable, lastRunAt: presented.lastRunAt, inputs: newForm)
        var flow = AutomationRunFlow()
        XCTAssertNil(flow.tap(presented, notAllowed: "no"))
        let first = try XCTUnwrap(flow.form)

        XCTAssertNil(flow.submit(presented, current: current, sheet: first), "nothing is sent")
        XCTAssertEqual(flow.message, StartFormText.changed, "the owner is told why")
        XCTAssertNil(flow.dismissed(notAllowed: "no"), "the old sheet is still up: nothing presents yet")
        XCTAssertTrue(flow.form === first)

        flow.form = nil // the sheet's dismiss() clears the binding, then onDismiss runs
        XCTAssertNil(flow.dismissed(notAllowed: "no"))
        let second = try XCTUnwrap(flow.form, "the new sheet is up")
        XCTAssertFalse(second === first)
        XCTAssertEqual(second.fields, newForm)
        XCTAssertEqual(flow.formAutomation, current)
        XCTAssertEqual(second.notice, StartFormText.changed, "the new sheet says why it replaced the old one")
        XCTAssertNil(flow.message, "the sheet carries it, not the line under the rows")
        XCTAssertNil(first.notice)
        XCTAssertNil(flow.pendingReroute)
        XCTAssertNil(flow.dismissed(notAllowed: "no"), "a second close presents nothing more")

        // Its Run, the automation unchanged: sent, no "look at it again" left behind.
        flow.message = StartFormText.changed
        guard case let .sheet(sent, filled)? = flow.submit(current, current: current, sheet: second) else { return XCTFail("it sends") }
        XCTAssertEqual(sent, current)
        XCTAssertTrue(filled === second)
        XCTAssertNil(flow.message)
    }

    /// Round 3: the send is checked again right before the writer, with the automation as the replica holds it
    /// then: a newer record goes out as it is now; one that changed or left sends nothing and shows why.
    func testTheSendIsRevalidatedBeforeTheWriter() throws {
        let presented = try releaseWithForm(asksFirst: true)
        let sheet = StartFormSheetModel(name: presented.name, fields: presented.inputs)
        let newer = WorkbenchAutomation(id: presented.id, name: presented.name, kind: presented.kind, asksFirst: true,
                                        state: .running, lastRunAt: now, inputs: presented.inputs)
        var flow = AutomationRunFlow()
        guard case let .sheet(fresh, same)? = flow.revalidate(.sheet(presented, sheet), current: newer) else { return XCTFail("it sends") }
        XCTAssertEqual(fresh, newer)
        XCTAssertTrue(same === sheet)

        XCTAssertNil(flow.revalidate(.sheet(presented, sheet), current: nil), "gone")
        XCTAssertEqual(flow.message, StartFormText.changed)
        flow.message = nil
        let changed = WorkbenchAutomation(id: presented.id, name: presented.name, kind: presented.kind, asksFirst: true,
                                          state: .runnable, inputs: [StartFormField(key: "region", label: "Region", type: .text)])
        XCTAssertNil(flow.revalidate(.sheet(presented, sheet), current: changed), "a changed form")
        XCTAssertEqual(flow.message, StartFormText.changed)
        XCTAssertNil(flow.form, "nothing presents from a send")

        let plain = try XCTUnwrap(try demoSnapshot(now: now).workbench(DemoSeed.acmeID)?.automations?.first)
        guard case let .run(again, confirmed: true)? = flow.revalidate(.run(plain, confirmed: true), current: plain) else {
            return XCTFail("unchanged sends")
        }
        XCTAssertEqual(again, plain)
    }

    /// The dialog's Run on a recipe whose form appeared meanwhile: once the dialog has closed, the sheet is up; a
    /// recipe that dropped its form and its confirmation runs at once; one that can no longer run is refused.
    func testRerouteFromTheDialog() throws {
        let plain = try XCTUnwrap(try demoSnapshot(now: now).workbench(DemoSeed.acmeID)?.automations?.first)
        var flow = AutomationRunFlow()
        XCTAssertNil(flow.tap(plain, notAllowed: "no"))
        XCTAssertEqual(flow.confirming, plain)
        let withForm = try releaseWithForm(asksFirst: true)
        XCTAssertNil(flow.submit(plain, current: withForm, sheet: nil))
        flow.confirming = nil
        XCTAssertNil(flow.dismissed(notAllowed: "no"))
        XCTAssertEqual(flow.form?.fields, [Self.project])
        XCTAssertEqual(flow.form?.notice, StartFormText.changed)
        XCTAssertNil(flow.message)

        var direct = AutomationRunFlow()
        _ = direct.tap(plain, notAllowed: "no")
        let dropped = WorkbenchAutomation(id: plain.id, name: plain.name, kind: plain.kind, asksFirst: false, state: .runnable)
        _ = direct.submit(plain, current: dropped, sheet: nil)
        direct.confirming = nil
        guard case let .run(sent, confirmed)? = direct.dismissed(notAllowed: "no") else { return XCTFail("it runs") }
        XCTAssertEqual(sent, dropped)
        XCTAssertFalse(confirmed)

        var refused = AutomationRunFlow()
        _ = refused.tap(plain, notAllowed: "no")
        let off = WorkbenchAutomation(id: plain.id, name: plain.name, kind: plain.kind, asksFirst: true, state: .disabled)
        XCTAssertNil(refused.submit(plain, current: off, sheet: nil))
        refused.confirming = nil
        XCTAssertNil(refused.dismissed(notAllowed: "no"))
        XCTAssertNil(refused.form)
        XCTAssertEqual(refused.message, StartFormText.changed)

        var unchanged = AutomationRunFlow()
        guard case let .run(again, confirmed: true)? = unchanged.submit(plain, current: plain, sheet: nil) else {
            return XCTFail("unchanged sends, confirmed")
        }
        XCTAssertEqual(again, plain)
        XCTAssertNil(unchanged.message)
    }

    /// A recipe without a form runs as before: the same route, the same params, no `input` key.
    func testNoInputsRecipeUnchanged() async throws {
        let release = try XCTUnwrap(try demoSnapshot(now: now).workbench(DemoSeed.acmeID)?.automations?.first)
        XCTAssertTrue(release.inputs.isEmpty)
        XCTAssertEqual(StartFormRoute(release), .confirm)
        XCTAssertEqual(StartFormRoute(WorkbenchAutomation(id: 1, name: "A", kind: .manual, asksFirst: false, state: .runnable)), .send)

        let (writer, store, _) = try sendingWriter()
        try await writer.runAutomation(release, workbenchID: DemoSeed.acmeID, confirmed: true)
        let row = try XCTUnwrap(store.pendingActions().first)
        XCTAssertNil(row.action.params["input"])
        XCTAssertEqual(row.action.params, try AutomationRunParams(workbenchID: DemoSeed.acmeID, confirmed: true).wireParams())
    }

    /// The hub refuses a run whose form changed meanwhile (offline, or an old phone): the row shows its message with
    /// Dismiss, as every refusal does.
    func testHubRefusalShownOnRow() async throws {
        // The hub's texts, verbatim: Go's `automations.MsgStartFormNeededOnPhone`, a `ValidateInput` refusal, and
        // the handler's unreadable form.
        let refusals: [(ActionReason, String)] = [
            (.conflict, "This automation now needs its start form — refresh and try again, or update Watchtower on the iPhone"),
            (.invalidParams, "Project must be one of WT"),
            (.conflict, "This automation can't be read on your tower")
        ]
        for (reason, message) in refusals {
            let (writer, store, outbox) = try sendingWriter()
            try await writer.runAutomation(try releaseWithForm(), workbenchID: DemoSeed.acmeID, confirmed: true,
                                           input: ["project": .string("OPS")])
            var echo = try XCTUnwrap(store.pendingActions().first).action
            echo.status = .failed
            echo.reason = reason
            echo.errorMessage = message
            try await outbox.applyEcho(echo)
            var snapshot = try demoSnapshot(now: now)
            snapshot.pending = try store.pendingActions()
            let row = model(snapshot).rows[0]
            XCTAssertEqual(row.failure?.message, message)
            XCTAssertEqual(row.action, .run, "a refused run can be sent again")
        }
    }

    /// A form that did not fit the hub's record runs from the Mac; a form this build cannot read never runs.
    func testFormOnMacAndUnreadableFormsDoNotRun() throws {
        var snapshot = try demoSnapshot(now: now)
        snapshot.workbenches = try snapshot.workbenches.map { workbench in
            guard workbench.id == DemoSeed.acmeID else { return workbench }
            return try self.workbench(release: ["state": "form_on_mac", "inputs": NSNull()])
        }
        XCTAssertEqual(model(snapshot).rows[0].action, .unavailable(TowerHost.mac.startFormOnTower), "the demo has no heartbeat: a Mac")
        XCTAssertEqual(TowerHost.mac.startFormOnTower, "Run this automation from the Mac")
        XCTAssertEqual(TowerHost.server(device: nil).startFormOnTower, "Run this automation on your tower")
        XCTAssertEqual(TowerHost.server(device: nil).startFormFooter, "Runs on your tower. You'll get a notice when it ends.")

        snapshot.workbenches = try snapshot.workbenches.map { workbench in
            guard workbench.id == DemoSeed.acmeID else { return workbench }
            return try self.workbench(release: ["inputs": [["key": "when", "label": "When", "type": "date"]]])
        }
        let release = try XCTUnwrap(snapshot.workbench(DemoSeed.acmeID)?.automations?.first)
        XCTAssertTrue(release.inputsUnreadable)
        XCTAssertEqual(StartFormRoute(release), .unreadable)
        XCTAssertEqual(model(snapshot).rows[0].action, .unavailable(StartFormText.unreadable))
        XCTAssertEqual(StartFormText.unreadable, "Update Watchtower to fill this form")
    }

    /// The Release notes run's outbox row "r1".
    private func runRow(state: PendingAction.State = .pending, echoStatus: ActionStatus? = nil, answeredAt: Date? = nil) -> PendingAction {
        PendingAction(
            id: "r1",
            action: ActionRequestPayload(
                id: "r1", kind: .automationRun, entityID: "71", createdAt: now, deviceID: DemoSeed.device.deviceID),
            entityRecordName: BoardWriter.automationRecordName(71), createdAt: now, state: state, errorMessage: nil,
            reason: nil, result: nil, echoStatus: echoStatus, actionSeq: 1, epoch: nil, delivery: .sent,
            undeliveredReason: nil, answeredAt: answeredAt)
    }

    private func appliedEcho(_ id: String) -> ActionRequestPayload {
        var echo = ActionRequestPayload(
            id: id, kind: .automationRun, entityID: "71", createdAt: now, deviceID: DemoSeed.device.deviceID)
        echo.status = .applied
        return echo
    }

    /// The demo Acme workbench whose Release notes finished a run at `at`.
    private func ranRelease(at: Date) throws -> Workbench {
        try workbench(release: ["last_run_at": DemoSeed.JSON.stamp(at)])
    }

    /// The demo Acme workbench with Release notes' wire fields replaced by `fields`.
    private func workbench(release fields: [String: Any]) throws -> Workbench {
        let slice = try XCTUnwrap(DemoSeed.workbenchSlices(now: now).first {
            $0.0 == .workbench && ($0.1["id"] as? Int64) == DemoSeed.acmeID
        })
        var json = slice.1
        var automations = try XCTUnwrap(json["automations"] as? [[String: Any]])
        automations[0].merge(fields) { _, new in new }
        json["automations"] = automations
        return try mirror(Workbench.self, json)
    }
}
