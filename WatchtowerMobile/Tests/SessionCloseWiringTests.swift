import WatchtowerKit
import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// Closing a session from the phone (phone session close spec §2, §3, §7; mockup screens 1–6): Close Session… in the
/// session's menu and the list's long press under the typing grant, the confirmation that names a working agent,
/// `session_close` with `{}` and its feed row, and the applied outcome (closed: pop and toast; kept: the kept card;
/// a refusal: a failed notice), over the demo board and a real outbox.
@MainActor
final class SessionCloseWiringTests: XCTestCase {
    private let now = Date()

    private struct Fixture {
        let store: ReplicaStore
        let outbox: ActionOutbox
        let starter: SessionStarter
    }

    /// The app's wiring: `HubSession.appliedObserver` hands the outbox's applied echoes to the starter.
    private func makeFixture() async throws -> Fixture {
        let store = try TestPhone.replica()
        let outbox = ActionOutbox(transport: try TestPhone.transport(), store: store, deviceID: DemoSeed.device.deviceID)
        let starter = SessionStarter.sending(through: outbox, store: store) { _, _ in }
        let answerer = AskAnswerer.sending(through: outbox, store: store, drafts: AskDraftStore())
        await outbox.setAppliedObserver(HubSession.appliedObserver(askAnswerer: answerer, sessionStarts: starter))
        return Fixture(store: store, outbox: outbox, starter: starter)
    }

    private func snapshot(_ store: ReplicaStore? = nil, heartbeatAge: TimeInterval = 10) throws -> WorkbenchReplicaSnapshot {
        var snapshot = try demoSnapshot(now: now)
        snapshot.pending = try store?.pendingActions() ?? []
        let at = now.addingTimeInterval(-heartbeatAge)
        snapshot.heartbeat = HeartbeatPayload(
            updatedAt: at, appVersion: "1.0", hubID: "hub", macName: "Acme Mac", flavor: .default,
            lastPublishAt: at, lastRelayAt: at, relayBacklog: 0, accounts: [],
            enabledAt: at, ownerUser: "_user", sharing: .none
        )
        return snapshot
    }

    private func grant(typing: Bool) -> DeviceGrant {
        DeviceGrant(
            deviceID: DemoSeed.device.deviceID, hubID: "hub", name: "Demo iPhone", scope: .private, linked: true,
            typingAllowed: typing, startSessionsAllowed: false
        )
    }

    private func actions(
        _ id: Int64,
        _ replica: WorkbenchReplicaSnapshot,
        grant: DeviceGrant? = nil,
        requested: Bool = true,
        starter: SessionStarter? = nil
    ) throws -> SessionActionsModel {
        SessionActionsModel(
            session: try XCTUnwrap(replica.session(id)), snapshot: replica, inFlight: starter?.inFlight ?? [], now: now,
            grant: grant ?? self.grant(typing: true), typingRequested: requested, closeResult: starter?.closeResults[id]
        )
    }

    private func echo(
        _ fixture: Fixture,
        _ status: ActionStatus,
        reason: ActionReason? = nil,
        result: [String: JSONValue]? = nil,
        message: String? = nil
    ) async throws {
        var echo = try XCTUnwrap(fixture.store.pendingActions().first).action
        echo.status = status
        echo.reason = reason
        echo.result = result
        echo.errorMessage = message
        try await fixture.outbox.applyEcho(echo)
    }

    private func closeResult(_ outcome: String, summary: String, kept: [[String: String]] = []) -> [String: JSONValue] {
        [
            "outcome": .string(outcome), "summary": .string(summary),
            "kept": .array(kept.map { item in .object(item.mapValues { .string($0) }) })
        ]
    }

    // MARK: - Where it shows

    func testCloseHiddenWithoutTypingGrant() throws {
        let replica = try snapshot()
        for id: Int64 in [11, 13] {
            let refused = try actions(id, replica, grant: grant(typing: false))
            XCTAssertFalse(refused.canClose, "the tower's typing grant is off")
            XCTAssertFalse(WorkchatModel.menu(actions: refused, targetID: nil).contains(.close))
            XCTAssertEqual(WorkchatModel.listMenu(actions: refused), [])
            XCTAssertFalse(try actions(id, replica, requested: false).canClose, "the phone's own typing toggle is off")
            let noGrant = SessionActionsModel(session: try XCTUnwrap(replica.session(id)), snapshot: replica, inFlight: [], now: now)
            XCTAssertFalse(noGrant.canClose, "no grant yet")
        }
    }

    func testCloseShownForLiveAndEndedSessions() throws {
        let replica = try snapshot()
        let live = try actions(11, replica)
        XCTAssertTrue(live.canClose)
        let menu = WorkchatModel.menu(actions: live, targetID: 430, handsOver: true)
        XCTAssertEqual(menu.last, .close, "Close Session… sits last, after the hand-over")
        XCTAssertEqual(menu.filter { $0 == .close }.count, 1)

        let ended = try actions(13, replica)
        XCTAssertFalse(try XCTUnwrap(replica.session(13)).live)
        XCTAssertTrue(ended.canClose, "a session that does not run closes too")
        XCTAssertEqual(WorkchatModel.menu(actions: ended, targetID: nil), [.report, .close])

        XCTAssertEqual(WorkchatMenuItem.close.title, "Close Session…")
        XCTAssertTrue(WorkchatMenuItem.close.isDestructive)
        XCTAssertTrue(WorkchatMenuItem.close.startsSection, "a divider above it")
        XCTAssertFalse(WorkchatMenuItem.report.startsSection)
    }

    func testLiveConfirmationAsksToStopAndClose() throws {
        let replica = try snapshot()
        let live = try actions(11, replica).closeConfirmation
        XCTAssertEqual(live.title, "The agent is working. Stop it and close this session?")
        XCTAssertEqual(live.button, "Stop and Close")
        XCTAssertEqual(live.detail, "Its worktree and branch are removed only if it has no unsaved changes and its commits are merged or pushed.")

        let ended = try actions(13, replica).closeConfirmation
        XCTAssertEqual(ended.title, "Close this session?")
        XCTAssertEqual(ended.button, "Close Session")
        XCTAssertEqual(ended.detail, live.detail)
    }

    // MARK: - The send and its row

    /// The close carries `stop` from the confirmation tapped (codex P1-2): the tower stops only an agent the owner
    /// was told it would stop.
    func testCloseSendsSessionCloseWithItsStop() async throws {
        let fixture = try await makeFixture()
        let sent = try await fixture.starter.close(sessionID: 11, stop: true)
        XCTAssertTrue(sent)
        let row = try XCTUnwrap(fixture.store.pendingActions().first)
        XCTAssertEqual(row.action.kind, .sessionClose)
        XCTAssertEqual(row.entityRecordName, "terminal_session-11")
        XCTAssertEqual(row.action.params, ["stop": .bool(true)])

        let sending = try actions(11, try snapshot(fixture.store), starter: fixture.starter)
        XCTAssertEqual(sending.closeRows.map(\.state), [.sending("Sending…")])
        XCTAssertEqual(sending.closeRows.first?.title, "Close")
        XCTAssertEqual(sending.closeRows.first?.line, "Close · Sending…")
        XCTAssertFalse(sending.canClose, "one close at a time")
        XCTAssertTrue(sending.stopRows.isEmpty, "a close is not a stop")

        let asleep = try actions(11, try snapshot(fixture.store, heartbeatAge: 3_600), starter: fixture.starter)
        XCTAssertEqual(asleep.closeRows.first?.line, "Close · Waiting for your tower…")

        try await echo(fixture, .received)
        let received = try actions(11, try snapshot(fixture.store, heartbeatAge: 3_600), starter: fixture.starter)
        XCTAssertEqual(received.closeRows.first?.line, "Close · Closing on your tower…", "the tower has it, asleep or not")

        try await fixture.starter.close(sessionID: 13, stop: false)
        let ended = try XCTUnwrap(fixture.store.pendingActions().first { $0.entityRecordName == "terminal_session-13" })
        XCTAssertEqual(ended.action.params, ["stop": .bool(false)], "a finished session's confirmation stops nothing")
    }

    // MARK: - The outcome

    func testClosedOutcomePopsAndToasts() async throws {
        let fixture = try await makeFixture()
        try await fixture.starter.close(sessionID: 13, stop: false)
        try await echo(fixture, .applied, result: closeResult("closed", summary: "Removed 1 worktree and 1 branch."))
        try await poll({ fixture.starter.closeResults[13] != nil }, "the applied observer reached the starter")

        let replica = try snapshot(fixture.store)
        XCTAssertTrue(replica.pending.isEmpty, "applied removed the row")
        let closed = try actions(13, replica, starter: fixture.starter)
        XCTAssertTrue(closed.isClosed, "the session screen pops back to the workbench")
        XCTAssertNil(closed.keptNotice)
        XCTAssertTrue(closed.closeRows.isEmpty)
        let toast = try XCTUnwrap(fixture.starter.closedToast)
        XCTAssertEqual(toast.sessionID, 13)
        XCTAssertEqual(toast.title, "Session closed")
        XCTAssertEqual(toast.summary, "Removed 1 worktree and 1 branch.")
        XCTAssertTrue(toast.isShown(at: now), "shown now")
        XCTAssertFalse(toast.isShown(at: Date().addingTimeInterval(SessionStarter.toastTime + 1)), "for a few seconds")
        XCTAssertTrue(fixture.starter.keptToOpen.isEmpty, "a close from the session screen opens nothing")
        XCTAssertFalse(try actions(11, replica, starter: fixture.starter).isClosed, "only that session")
    }

    func testKeptOutcomeShowsKeptNoticeWithReasons() async throws {
        let fixture = try await makeFixture()
        try await fixture.starter.close(sessionID: 13, stop: false, listWorkbenchID: 1)
        try await echo(fixture, .applied, result: closeResult("kept", summary: "Kept 2 items.", kept: [
            ["kind": "worktree", "name": "login-crash", "reason": "uncommitted_changes", "detail": "2 files"],
            ["kind": "branch", "name": "fix/login-crash", "reason": "unpushed_commits", "detail": ""]
        ]))
        try await poll({ fixture.starter.closeResults[13] != nil }, "the applied observer reached the starter")

        let kept = try actions(13, try snapshot(fixture.store), starter: fixture.starter)
        XCTAssertFalse(kept.isClosed, "the session stays")
        let notice = try XCTUnwrap(kept.keptNotice)
        XCTAssertEqual(notice.title, "Not closed: work was kept")
        XCTAssertEqual(notice.lines.map(\.text), [
            "Worktree login-crash: uncommitted changes",
            "Branch fix/login-crash: not pushed"
        ])
        XCTAssertEqual(
            notice.body, "The session stays. Commit or push the work, then close it again, or clean it up on your tower.")
        XCTAssertTrue(kept.canClose, "closing again is allowed")
        XCTAssertEqual(
            fixture.starter.keptToOpen, [13: 1], "a close from the list opens the session to show the card")
        let pending = try snapshot(fixture.store).pending
        XCTAssertEqual(fixture.starter.sessionToOpen(pending: pending, workbenchID: 1), 13)
        XCTAssertNil(fixture.starter.sessionToOpen(pending: pending, workbenchID: 2), "the picker moved to another workbench")
        XCTAssertNil(fixture.starter.closedToast)

        fixture.starter.opened(13)
        XCTAssertTrue(fixture.starter.keptToOpen.isEmpty)
        fixture.starter.dismissKept(sessionID: 13)
        XCTAssertNil(try actions(13, try snapshot(fixture.store), starter: fixture.starter).keptNotice, "Dismiss")
    }

    /// The hub's own `failed` reason and an unknown one are not `ActionReason` cases (review M6): the echo decodes
    /// them to nil, and the row shows the hub's phone-safe message.
    func testFailedOutcomeWithHubReasonStrings() async throws {
        for raw in ["failed", "some_future_reason"] {
            let fixture = try await makeFixture()
            try await fixture.starter.close(sessionID: 11, stop: true)
            var json = try XCTUnwrap(
                JSONSerialization.jsonObject(with: JSONEncoder().encode(try XCTUnwrap(fixture.store.pendingActions().first).action))
                    as? [String: Any])
            json["status"] = "failed"
            json["reason"] = raw
            json["errorMessage"] = "Your tower hit an internal error closing this session — check it there"
            let echo = try JSONDecoder().decode(ActionRequestPayload.self, from: JSONSerialization.data(withJSONObject: json))
            XCTAssertNil(echo.reason, raw)
            try await fixture.outbox.applyEcho(echo)
            let refused = try actions(11, try snapshot(fixture.store), starter: fixture.starter)
            XCTAssertEqual(refused.closeRows.count, 1, raw)
            guard case .failed(let shown) = refused.closeRows.first?.state else {
                return XCTFail("\(raw): \(String(describing: refused.closeRows.first?.state))")
            }
            XCTAssertEqual(shown, "Your tower hit an internal error closing this session — check it there", raw)
            XCTAssertTrue(refused.canClose, "a refusal does not lock Close")
        }
    }

    /// The phone was relaunched while its closes were out (review I2): the new starter holds no `CloseAttempt`,
    /// and the late applied echoes still land — a closed one shows the toast, a kept one the card with the hub's
    /// own reason words; nothing opens a list screen.
    func testCloseOutcomeAfterRelaunch() async throws {
        let fixture = try await makeFixture()
        try await fixture.starter.close(sessionID: 13, stop: false, listWorkbenchID: 1)
        try await fixture.starter.close(sessionID: 11, stop: true, listWorkbenchID: 1)
        let relaunched = SessionStarter.sending(through: fixture.outbox, store: fixture.store) { _, _ in }
        let answerer = AskAnswerer.sending(through: fixture.outbox, store: fixture.store, drafts: AskDraftStore())
        await fixture.outbox.setAppliedObserver(HubSession.appliedObserver(askAnswerer: answerer, sessionStarts: relaunched))
        XCTAssertTrue(relaunched.closeAttempts.isEmpty, "a fresh starter knows no attempt")

        let pending = try fixture.store.pendingActions()
        var closed = try XCTUnwrap(pending.first { $0.entityRecordName == "terminal_session-13" }).action
        closed.status = .applied
        closed.result = closeResult("closed", summary: "Removed 1 worktree.")
        try await fixture.outbox.applyEcho(closed)
        var kept = try XCTUnwrap(pending.first { $0.entityRecordName == "terminal_session-11" }).action
        kept.status = .applied
        kept.result = closeResult("kept", summary: "", kept: [["kind": "session", "name": "this session", "reason": "reopened"]])
        try await fixture.outbox.applyEcho(kept)
        try await poll({ relaunched.closeResults.count == 2 }, "both echoes reached the relaunched starter")

        XCTAssertEqual(relaunched.closeResults[13]?.outcome, .closed)
        XCTAssertEqual(relaunched.closedToast?.sessionID, 13)
        XCTAssertEqual(relaunched.closedToast?.summary, "Removed 1 worktree.")
        XCTAssertEqual(relaunched.closeResults[11]?.outcome, .kept)
        let notice = try XCTUnwrap(try actions(11, try snapshot(fixture.store), starter: relaunched).keptNotice)
        XCTAssertEqual(notice.lines.map(\.text), ["this session: it was reopened on your tower"])
        XCTAssertTrue(relaunched.keptToOpen.isEmpty, "no attempt survived the relaunch, so no list opens")
    }

    func testFailedOutcomeShowsFailedNotice() async throws {
        let cases: [(ActionReason, String)] = [
            (.conflict, "The agent did not stop. Nothing was closed."),
            (.conflict, "This session is already closing."),
            (.notFound, "That session no longer exists."),
            (.writeFailed, "Could not clean up: database is locked. Nothing was removed."),
            (.conflict, "The agent started working again. Nothing was closed.")
        ]
        for (reason, message) in cases {
            let fixture = try await makeFixture()
            try await fixture.starter.close(sessionID: 11, stop: true)
            try await echo(fixture, .failed, reason: reason, message: message)
            let refused = try actions(11, try snapshot(fixture.store), starter: fixture.starter)
            XCTAssertEqual(refused.closeRows.map(\.state), [.failed(message)], message)
            XCTAssertNil(refused.keptNotice)
            XCTAssertFalse(refused.isClosed)
            XCTAssertTrue(refused.canClose, "a refusal does not lock Close")
            try fixture.starter.dismiss(try XCTUnwrap(refused.closeRows.first).pending)
            XCTAssertTrue(try fixture.store.pendingActions().isEmpty)
        }
    }

    /// Decision #86: an older tower answers the unknown kind `unsupported_in_poc`; the item is not hidden, the
    /// refusal says to update the Mac.
    func testCloseUnsupportedShowsUpdateHint() async throws {
        let fixture = try await makeFixture()
        try await fixture.starter.close(sessionID: 11, stop: true)
        try await echo(fixture, .failed, reason: .unsupportedInPOC, message: "Your tower's Watchtower can't do this yet — update it")
        let refused = try actions(11, try snapshot(fixture.store), starter: fixture.starter)
        XCTAssertEqual(refused.closeRows.map(\.state), [.failed("Update Watchtower on your tower to close sessions from here.")])
        XCTAssertTrue(refused.canClose)
    }

    func testCloseExpiredShowsFailure() async throws {
        let fixture = try await makeFixture()
        try await fixture.starter.close(sessionID: 11, stop: true)
        try await echo(fixture, .failed, reason: .expired)
        let expired = try actions(11, try snapshot(fixture.store), starter: fixture.starter)
        let text = try XCTUnwrap(ActionReason.expired.failureText)
        XCTAssertEqual(expired.closeRows.map(\.state), [.failed(text)])
        XCTAssertTrue(expired.canClose, "send it again")
    }

    func testListContextMenuOffersClose() throws {
        let replica = try snapshot()
        XCTAssertEqual(WorkchatModel.listMenu(actions: try actions(13, replica)), [.close])
        XCTAssertEqual(WorkchatModel.listMenu(actions: try actions(11, replica)), [.close], "a working session too")
        XCTAssertEqual(WorkchatModel.listMenu(actions: try actions(11, replica, requested: false)), [])
    }

    // MARK: - Review round 1

    /// A confirmation opened while the agent was idle: if the agent started working before the tap, the live one
    /// ("Stop and Close") is asked instead of sending; otherwise the tap sends.
    func testStaleConfirmationAsksAgainWhenTheAgentStarted() throws {
        let replica = try snapshot()
        let idle = try actions(13, replica).closeConfirmation
        let live = try actions(11, replica).closeConfirmation
        XCTAssertFalse(idle.stopsAgent)
        XCTAssertTrue(live.stopsAgent)
        XCTAssertEqual(idle.confirm(against: live), live, "the agent started: ask to stop it first")
        XCTAssertNil(live.confirm(against: live), "live already: send")
        XCTAssertNil(idle.confirm(against: idle), "still idle: send")
        XCTAssertNil(live.confirm(against: idle), "it stopped meanwhile: send, the stop is a no-op")
        XCTAssertNil(idle.confirm(against: nil), "the session is gone: the tower answers not_found")
    }

    /// A close the tower refused, sent from the list, opens the session so its refusal shows; one sent from the
    /// session screen opens nothing.
    func testRefusedListCloseOpensTheSession() async throws {
        for reason: ActionReason in [.conflict, .unsupportedInPOC, .expired, .outcomeUnknown] {
            let fixture = try await makeFixture()
            try await fixture.starter.close(sessionID: 13, stop: false, listWorkbenchID: 1)
            XCTAssertNil(fixture.starter.sessionToOpen(pending: try snapshot(fixture.store).pending, workbenchID: 1), "still on its way")
            try await echo(fixture, .failed, reason: reason, message: "no")
            let pending = try snapshot(fixture.store).pending
            XCTAssertEqual(fixture.starter.sessionToOpen(pending: pending, workbenchID: 1), 13, "\(reason)")
            XCTAssertNil(fixture.starter.sessionToOpen(pending: pending, workbenchID: 2), "not on another workbench")
            fixture.starter.opened(13)
            XCTAssertNil(fixture.starter.sessionToOpen(pending: pending, workbenchID: 1), "opened once")

            let screen = try await makeFixture()
            try await screen.starter.close(sessionID: 13, stop: false)
            try await echo(screen, .failed, reason: reason, message: "no")
            XCTAssertNil(screen.starter.sessionToOpen(pending: try snapshot(screen.store).pending, workbenchID: 1), "from the session: no push")
        }
    }

    /// `outcome_unknown` hides the session record: the open workchat reads the close's row without the session
    /// and shows the tower's sentence, not "Session not found".
    func testOutcomeUnknownReadsWithoutTheSession() async throws {
        let fixture = try await makeFixture()
        try await fixture.starter.close(sessionID: 99, stop: false)
        try await echo(fixture, .failed, reason: .outcomeUnknown)
        let replica = try snapshot(fixture.store)
        XCTAssertNil(replica.session(99), "the record is gone")
        let rows = SessionActionsModel.closeRows(sessionID: 99, snapshot: replica, now: now)
        XCTAssertEqual(rows.map(\.state), [.failed("The tower stopped during the close. Check the session on your tower.")])
        XCTAssertEqual(SessionStartText.closeNotConfirmed, "Close not finished")
        XCTAssertTrue(SessionActionsModel.closeRows(sessionID: 98, snapshot: replica, now: now).isEmpty, "only that session")
    }

    /// The Not delivered list never resends a close unconfirmed: the row is labelled and has no Retry.
    func testNotDeliveredCloseHasNoRetry() throws {
        let item = OutboxItem(
            id: "c", kind: .sessionClose, entityRecordName: "terminal_session-10", params: [:], createdAt: now, seq: 1,
            delivery: .undelivered, reason: .refused)
        let stop = OutboxItem(
            id: "s", kind: .sessionStop, entityRecordName: "terminal_session-10", params: [:], createdAt: now, seq: 2,
            delivery: .undelivered, reason: .refused)
        let model = NotDeliveredModel(
            items: [item, stop], snapshot: try demoSnapshot(now: now), macName: "Acme Mac", now: now, calendar: .current,
            retrying: [], errors: [:])
        let close = try XCTUnwrap(model.rows.first)
        XCTAssertTrue(close.summary.hasPrefix("Close "), close.summary)
        XCTAssertFalse(close.canRetry)
        XCTAssertTrue(close.detail.hasSuffix(" · Close it again from the session"), close.detail)
        XCTAssertTrue(try XCTUnwrap(model.rows.last).canRetry, "a stop keeps its Retry")
        XCTAssertFalse(NotDeliveredModel.retries(.sessionClose))
        XCTAssertTrue(NotDeliveredModel.retries(.sessionStop))
    }

    /// The attempt is registered before the enqueue: an echo that lands before the enqueue returns keeps its
    /// result and opens the kept card; a failing enqueue puts the previous result back.
    func testEchoBeforeEnqueueReturnsAndRollback() async throws {
        let box = StarterBox()
        let starter = SessionStarter(enqueue: { _, _, _ in
            try await box.enqueue()
        }, remove: { _ in }, recordConfirm: { _, _ in })
        box.starter = starter
        box.echo = closeEcho("a1", outcome: "kept")
        try await starter.close(sessionID: 13, stop: false, listWorkbenchID: 1)
        XCTAssertEqual(starter.closeResults[13]?.outcome, .kept, "the early echo's result stays")
        XCTAssertEqual(starter.keptToOpen, [13: 1], "the early echo still knew it came from the list")
        XCTAssertNil(starter.closeAttempts[13], "the echo took the attempt")

        box.echo = nil
        box.fails = true
        do {
            try await starter.close(sessionID: 13, stop: false, listWorkbenchID: 1)
            XCTFail("the enqueue threw")
        } catch {}
        XCTAssertEqual(starter.closeResults[13]?.outcome, .kept, "the previous result is back")
        XCTAssertNil(starter.closeAttempts[13], "no attempt left behind")
        XCTAssertTrue(starter.inFlight.isEmpty)
    }

    /// Review round 3: kept closes from two workbenches each keep their pending open; opening one leaves the other.
    func testKeptOpensFromTwoWorkbenchesBothSurvive() async throws {
        let box = StarterBox()
        let starter = SessionStarter(enqueue: { _, _, _ in try await box.enqueue() }, remove: { _ in }, recordConfirm: { _, _ in })
        box.starter = starter
        box.echo = closeEcho("a1", outcome: "kept", sessionID: 13)
        try await starter.close(sessionID: 13, stop: false, listWorkbenchID: 1)
        box.echo = closeEcho("a2", outcome: "kept", sessionID: 11)
        try await starter.close(sessionID: 11, stop: true, listWorkbenchID: 2)
        XCTAssertEqual(starter.keptToOpen, [13: 1, 11: 2], "the second result does not overwrite the first")
        XCTAssertEqual(starter.sessionToOpen(pending: [], workbenchID: 1), 13)
        XCTAssertEqual(starter.sessionToOpen(pending: [], workbenchID: 2), 11)

        starter.opened(11)
        XCTAssertNil(starter.sessionToOpen(pending: [], workbenchID: 2), "the handled one goes")
        XCTAssertEqual(starter.sessionToOpen(pending: [], workbenchID: 1), 13, "the other stays")
    }

    /// Review round 3: Dismiss on the kept card also drops its pending open, so coming back to the workbench does
    /// not push a screen without the card.
    func testDismissKeptDropsThePendingOpen() async throws {
        let box = StarterBox()
        let starter = SessionStarter(enqueue: { _, _, _ in try await box.enqueue() }, remove: { _ in }, recordConfirm: { _, _ in })
        box.starter = starter
        box.echo = closeEcho("a1", outcome: "kept", sessionID: 13)
        try await starter.close(sessionID: 13, stop: false, listWorkbenchID: 1)
        XCTAssertEqual(starter.sessionToOpen(pending: [], workbenchID: 1), 13)
        starter.dismissKept(sessionID: 13)
        XCTAssertNil(starter.closeResults[13], "the card goes")
        XCTAssertNil(starter.sessionToOpen(pending: [], workbenchID: 1), "and nothing is opened for it")
    }

    /// Review round 4: two kept results on one workbench each get their card. The first opens; the second stays
    /// queued while the first is on top (pushing it would replace that screen), and opens once it is dismissed.
    func testSecondKeptResultWaitsForTheFirstScreen() async throws {
        let box = StarterBox()
        let starter = SessionStarter(enqueue: { _, _, _ in try await box.enqueue() }, remove: { _ in }, recordConfirm: { _, _ in })
        box.starter = starter
        box.echo = closeEcho("a1", outcome: "kept", sessionID: 13)
        try await starter.close(sessionID: 13, stop: false, listWorkbenchID: 1)
        box.echo = closeEcho("a2", outcome: "kept", sessionID: 11)
        try await starter.close(sessionID: 11, stop: true, listWorkbenchID: 1)
        func step(_ open: SessionRoute?) -> SessionRoute? {
            WorkbenchView.nextCloseOpen(starter, pending: [], workbenchID: 1, open: open, onScreen: nil)
        }

        let first = try XCTUnwrap(step(nil), "the first opens")
        XCTAssertEqual(first, SessionRoute(id: 11))
        XCTAssertNil(step(first), "nothing pushed over the first")
        XCTAssertEqual(starter.keptToOpen, [13: 1], "the second is not consumed while the first is on top")
        XCTAssertEqual(step(nil), SessionRoute(id: 13), "after the dismissal it opens")
        XCTAssertTrue(starter.keptToOpen.isEmpty)
        XCTAssertNil(step(nil))
    }

    /// Review round 5: a result queued for the session already on top (pushed elsewhere, over the list's own push)
    /// is shown there: it is consumed, and backing out to the list does not push it a second time.
    func testResultForTheSessionOnTopIsConsumedNotDeferred() async throws {
        let box = StarterBox()
        let starter = SessionStarter(enqueue: { _, _, _ in try await box.enqueue() }, remove: { _ in }, recordConfirm: { _, _ in })
        box.starter = starter
        box.echo = closeEcho("a1", outcome: "kept", sessionID: 13)
        try await starter.close(sessionID: 13, stop: false, listWorkbenchID: 1)
        let onTop = AlertDestination.session(hubID: "hub", sessionID: 13)
        XCTAssertNil(WorkbenchView.nextCloseOpen(starter, pending: [], workbenchID: 1, open: SessionRoute(id: 11), onScreen: onTop))
        XCTAssertTrue(starter.keptToOpen.isEmpty, "consumed: its own screen shows it")
        XCTAssertNil(WorkbenchView.nextCloseOpen(starter, pending: [], workbenchID: 1, open: nil, onScreen: nil), "no second push")
    }

    /// Review round 5: a refused close queued while the list's push shows another session opens after the dismissal.
    func testRefusedResultWaitsForTheOpenScreen() async throws {
        let fixture = try await makeFixture()
        try await fixture.starter.close(sessionID: 13, stop: false, listWorkbenchID: 1)
        try await echo(fixture, .failed, reason: .conflict, message: "no")
        let pending = try snapshot(fixture.store).pending
        func step(_ open: SessionRoute?) -> SessionRoute? {
            WorkbenchView.nextCloseOpen(fixture.starter, pending: pending, workbenchID: 1, open: open, onScreen: nil)
        }
        XCTAssertNil(step(SessionRoute(id: 11)), "waits while another session is open")
        XCTAssertEqual(fixture.starter.sessionToOpen(pending: pending, workbenchID: 1), 13, "still queued")
        XCTAssertEqual(step(nil), SessionRoute(id: 13), "opens after the dismissal")
        XCTAssertNil(step(nil))
    }

    private func closeEcho(_ id: String, outcome: String, sessionID: Int64 = 13) -> ActionRequestPayload {
        var echo = ActionRequestPayload(id: id, kind: .sessionClose, entityID: String(sessionID), params: [:], createdAt: now)
        echo.status = .applied
        echo.result = closeResult(outcome, summary: "s", kept: [["kind": "worktree", "name": "a", "reason": "uncommitted_changes"]])
        return echo
    }

    /// Kind words: worktree and branch are named, an lsreg entry or an unknown kind shows its name only; two items
    /// with one kind and name keep distinct ids.
    func testKeptLinesKindWordsAndIDs() throws {
        let result = try XCTUnwrap(SessionCloseResult.decode(closeResult("kept", summary: "", kept: [
            ["kind": "worktree", "name": "a", "reason": "uncommitted_changes"],
            ["kind": "branch", "name": "b", "reason": "unpushed_commits"],
            ["kind": "lsreg", "name": "c", "reason": "uncommitted_changes"],
            ["kind": "future_kind", "name": "c", "reason": "uncommitted_changes"],
            ["kind": "future_kind", "name": "c", "reason": "uncommitted_changes"]
        ])))
        let notice = SessionActionsModel.KeptNotice(result)
        XCTAssertEqual(notice.lines.map(\.id), [0, 1, 2, 3, 4])
        XCTAssertEqual(notice.lines.map(\.kind), ["Worktree", "Branch", nil, nil, nil])
        XCTAssertEqual(notice.lines[2].text, "c: uncommitted changes")
        XCTAssertEqual(notice.toneUses, [ToneUse(element: "kept close card", tone: .waitingForYou, role: .waiting)])
    }

    /// The list does not push a second screen for a session already open (its own push, or one on top elsewhere).
    func testListOpensForCloseOnlyWhenNotOnScreen() {
        XCTAssertTrue(WorkbenchView.opensForClose(13, open: nil, onScreen: nil))
        XCTAssertFalse(WorkbenchView.opensForClose(13, open: SessionRoute(id: 13), onScreen: nil))
        XCTAssertTrue(WorkbenchView.opensForClose(13, open: SessionRoute(id: 11), onScreen: nil))
        XCTAssertFalse(WorkbenchView.opensForClose(13, open: nil, onScreen: .session(hubID: "hub", sessionID: 13)))
        XCTAssertTrue(WorkbenchView.opensForClose(13, open: nil, onScreen: .session(hubID: "hub", sessionID: 11)))
    }

    /// Review round 2: a tap on the idle confirmation after the agent started working puts the live one on screen
    /// whether SwiftUI runs the button's action before the dialog's dismissal or after it, and sends nothing; the
    /// live one's own tap sends.
    func testReaskSurvivesEitherOrder() throws {
        let replica = try snapshot()
        let idle = try actions(13, replica).closeConfirmation
        let live = try actions(11, replica).closeConfirmation

        var actionFirst = CloseAsk(shown: idle)
        XCTAssertFalse(actionFirst.tapped(idle, current: live), "nothing sent")
        XCTAssertEqual(actionFirst, CloseAsk(shown: idle, reask: live), "waits for the old dialog")
        actionFirst.shown = nil
        actionFirst.dismissed()
        XCTAssertEqual(actionFirst, CloseAsk(shown: live, reask: nil), "asked after the dismissal")

        var dismissalFirst = CloseAsk(shown: idle)
        dismissalFirst.shown = nil
        dismissalFirst.dismissed()
        XCTAssertFalse(dismissalFirst.tapped(idle, current: live))
        XCTAssertEqual(dismissalFirst, CloseAsk(shown: live, reask: nil), "asked at once")

        var sends = CloseAsk(shown: live)
        XCTAssertTrue(sends.tapped(live, current: live), "Stop and Close sends")
        sends.shown = nil
        sends.dismissed()
        XCTAssertEqual(sends, CloseAsk(shown: nil, reask: nil), "and asks nothing more")
    }

    /// The Watchman chat's close rows do not need the session: after `outcome_unknown` its record is gone and the
    /// refusal and its Dismiss stay.
    func testWatchmanCloseRowsWithoutTheSession() async throws {
        let fixture = try await makeFixture()
        try await fixture.starter.close(sessionID: 99, stop: false)
        try await echo(fixture, .failed, reason: .outcomeUnknown)
        let replica = try snapshot(fixture.store)
        let status = SessionCloseStatusView(actions: nil, sessionID: 99, snapshot: replica, now: now)
        XCTAssertEqual(status.rows.map(\.state), [.failed(SessionStartText.closeOutcomeUnknown)])
        XCTAssertNil(status.kept)
        let live = SessionCloseStatusView(actions: try actions(11, replica), sessionID: 11, snapshot: replica, now: now)
        XCTAssertTrue(live.rows.isEmpty, "another session's rows are not read")
    }

    /// The Watchman chat's ⋯ menu offers Close Session… under the same grant as the workchat.
    func testWatchmanScreenOffersClose() throws {
        let replica = try snapshot()
        XCTAssertEqual(SessionScreenContent.watchmanMenu(actions: try actions(11, replica)), [.close])
        XCTAssertEqual(SessionScreenContent.watchmanMenu(actions: try actions(11, replica, grant: grant(typing: false))), [])
        XCTAssertEqual(SessionScreenContent.watchmanMenu(actions: nil), [], "the session is gone")
    }
}

/// The starter whose enqueue a test scripts: hands the starter an echo before returning, or throws.
@MainActor
private final class StarterBox {
    weak var starter: SessionStarter?
    var echo: ActionRequestPayload?
    var fails = false

    func enqueue() throws -> String {
        struct Refused: Error {}
        if fails { throw Refused() }
        if let echo { starter?.receiveApplied(echo) }
        return echo?.id ?? "a2"
    }
}
