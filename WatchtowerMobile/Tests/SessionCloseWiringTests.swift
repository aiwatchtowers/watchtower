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
        let starter = SessionStarter.sending(through: outbox, store: store)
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
        XCTAssertEqual(live.detail, "Its worktree and branch are removed only if nothing unsaved or unmerged is left.")

        let ended = try actions(13, replica).closeConfirmation
        XCTAssertEqual(ended.title, "Close this session?")
        XCTAssertEqual(ended.button, "Close Session")
        XCTAssertEqual(ended.detail, live.detail)
    }

    // MARK: - The send and its row

    func testCloseSendsSessionCloseWithEmptyParams() async throws {
        let fixture = try await makeFixture()
        let sent = try await fixture.starter.close(sessionID: 11)
        XCTAssertTrue(sent)
        let row = try XCTUnwrap(fixture.store.pendingActions().first)
        XCTAssertEqual(row.action.kind, .sessionClose)
        XCTAssertEqual(row.entityRecordName, "terminal_session-11")
        XCTAssertEqual(row.action.params, [:])

        let sending = try actions(11, try snapshot(fixture.store), starter: fixture.starter)
        XCTAssertEqual(sending.closeRows.map(\.state), [.sending("Sending…")])
        XCTAssertEqual(sending.closeRows.first?.title, "Close")
        XCTAssertEqual(sending.closeRows.first?.line, "Close · Sending…")
        XCTAssertFalse(sending.canClose, "one close at a time")
        XCTAssertTrue(sending.stopRows.isEmpty, "a close is not a stop")

        let asleep = try actions(11, try snapshot(fixture.store, heartbeatAge: 3_600), starter: fixture.starter)
        XCTAssertEqual(asleep.closeRows.first?.line, "Close · Waiting for your Mac…")

        try await echo(fixture, .received)
        let received = try actions(11, try snapshot(fixture.store, heartbeatAge: 3_600), starter: fixture.starter)
        XCTAssertEqual(received.closeRows.first?.line, "Close · Closing on your tower…", "the tower has it, asleep or not")
    }

    // MARK: - The outcome

    func testClosedOutcomePopsAndToasts() async throws {
        let fixture = try await makeFixture()
        try await fixture.starter.close(sessionID: 13)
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
        XCTAssertNil(fixture.starter.keptToOpen, "a close from the session screen opens nothing")
        XCTAssertFalse(try actions(11, replica, starter: fixture.starter).isClosed, "only that session")
    }

    func testKeptOutcomeShowsKeptNoticeWithReasons() async throws {
        let fixture = try await makeFixture()
        try await fixture.starter.close(sessionID: 13, fromList: true)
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
            notice.body, "The session stays. Commit or push the work, then close it again, or finish it in Clean Up on your Mac.")
        XCTAssertTrue(kept.canClose, "closing again is allowed")
        XCTAssertEqual(fixture.starter.keptToOpen, 13, "a close from the list opens the session to show the card")
        XCTAssertNil(fixture.starter.closedToast)

        fixture.starter.openedKept()
        XCTAssertNil(fixture.starter.keptToOpen)
        fixture.starter.dismissKept(sessionID: 13)
        XCTAssertNil(try actions(13, try snapshot(fixture.store), starter: fixture.starter).keptNotice, "Dismiss")
    }

    func testFailedOutcomeShowsFailedNotice() async throws {
        let cases: [(ActionReason, String)] = [
            (.conflict, "The agent did not stop. Nothing was closed."),
            (.conflict, "This session is already closing."),
            (.notFound, "That session no longer exists."),
            (.writeFailed, "Could not clean up: database is locked. Nothing was removed.")
        ]
        for (reason, message) in cases {
            let fixture = try await makeFixture()
            try await fixture.starter.close(sessionID: 11)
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
        try await fixture.starter.close(sessionID: 11)
        try await echo(fixture, .failed, reason: .unsupportedInPOC, message: "Your tower's Watchtower can't do this yet — update it")
        let refused = try actions(11, try snapshot(fixture.store), starter: fixture.starter)
        XCTAssertEqual(refused.closeRows.map(\.state), [.failed("Update Watchtower on your Mac to close sessions from here.")])
        XCTAssertTrue(refused.canClose)
    }

    func testCloseExpiredShowsFailure() async throws {
        let fixture = try await makeFixture()
        try await fixture.starter.close(sessionID: 11)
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
}
