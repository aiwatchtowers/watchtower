import WatchtowerKit
import XCTest
@testable import WatchtowerMobile
@testable import WatchtowerSync

/// What stays of a Watchman start once its session is there (#3675): the target never says that Watchman works when it
/// does not, and the owner's goal goes only when Watchman has the session with it.
@MainActor
final class WatchmanStartEndTests: XCTestCase {
    private typealias Hub = WatchmanStartHub
    private let session = WatchmanStartHub.sessionID
    /// An armed target above the start's own.
    private let parent: Int64 = 300

    private func applied(_ hub: Hub) async throws {
        try await hub.answer(try await hub.start(), .applied, session: session)
        try await poll({ hub.starter.watchmanAttempts[Hub.target]?.outcome != nil }, "the answer")
    }

    @discardableResult
    private func failed(_ hub: Hub, _ reason: ActionReason, code: String? = nil, session: Int64?) async throws -> PendingAction {
        let row = try await hub.start()
        if session != nil { try await hub.answer(row, .held, session: session) }
        try await hub.answer(row, .failed, session: session, code: code, reason: reason, message: "No")
        return try XCTUnwrap(try hub.rows().first { $0.id == row.id })
    }

    private func shown(_ hub: Hub, heartbeatAge: TimeInterval = 10) throws -> WatchmanStartProgress {
        try XCTUnwrap(try hub.progress(heartbeatAge: heartbeatAge))
    }

    // MARK: - Watchman works on it, or not

    /// The sheet was closed before the record came: nothing of the start is left to come back.
    func testATakeBackNeverBringsAnEndedStartBack() async throws {
        let hub = try await Hub()
        try await applied(hub)
        hub.closeSheet()
        XCTAssertEqual(try shown(hub).caption, "Watchman works on it", "still on its way: the step it is on")
        try hub.publish(armed: true)
        XCTAssertNil(hub.starter.watchmanAttempts[Hub.target], "the start has done its job")
        try hub.publish(armed: false)
        XCTAssertNil(try hub.progress())
        hub.clock.advance(3_600)
        XCTAssertNil(try hub.progress())
        hub.openSheet()
        XCTAssertNil(try hub.progress(), "the form opens again")
    }

    func testAReachedGoalNeverSaysWatchmanWorks() async throws {
        let hub = try await Hub()
        try await applied(hub)
        try hub.publish(armed: true)
        XCTAssertEqual(try shown(hub).caption, "Watchman works on it")
        try hub.publish(armed: false, reachedAt: hub.clock.now)
        XCTAssertEqual(try shown(hub).phase, .working(session: session), "for the sheet that follows it")
        XCTAssertNil(try shown(hub).caption)
        hub.closeSheet()
        XCTAssertNil(try hub.progress(), "the form opens again")

        // Done before the phone saw it armed, with no sheet open.
        let quick = try await Hub()
        try await applied(quick)
        quick.closeSheet()
        try quick.publish(armed: false, reachedAt: quick.clock.now)
        XCTAssertNil(try quick.progress())
    }

    /// Seen with Watchman once: an open sheet goes on saying so, whatever the record says after.
    func testAnOpenSheetKeepsWhatItSaw() async throws {
        for goal in [Hub.params.goal, "Another goal"] {
            let hub = try await Hub()
            try await applied(hub)
            try hub.publish(armed: true)
            try hub.publish(armed: false, goal: goal)
            hub.clock.advance(3_600)
            XCTAssertEqual(try shown(hub).phase, .working(session: session))
            XCTAssertNil(try shown(hub).caption)
            hub.closeSheet()
            XCTAssertNil(try hub.progress())
        }
    }

    /// A sheet that follows the start under another subject (a gone target's, sent again from New session).
    func testASheetFollowsAStartByItsActionToo() async throws {
        let hub = try await Hub()
        try await applied(hub)
        let id = try XCTUnwrap(hub.starter.watchmanAttempts[Hub.target]?.actionID)
        let sheet = UUID()
        hub.starter.sheet(sheet, shows: Hub.untargeted, actionID: id)
        hub.closeSheet()
        try hub.publish(armed: true)
        XCTAssertEqual(try shown(hub).phase, .working(session: session))
        hub.starter.sheet(sheet, shows: Hub.untargeted)
        XCTAssertNil(try hub.progress(), "the sheet went on to something else")
    }

    func testAnUnconfirmedStartSendsTheOwnerToTheTower() async throws {
        let hub = try await Hub()
        try await applied(hub)
        XCTAssertNil(try shown(hub).unconfirmedSession)
        hub.clock.advance(180)
        XCTAssertEqual(try shown(hub).caption, SessionStartText.checkOnTower)
        XCTAssertEqual(try shown(hub).unconfirmedSession, session, "Open the session, not a disabled Open Watchman")

        let unnamed = try await Hub()
        try await unnamed.answer(try await unnamed.start(), .applied)
        try await poll({ unnamed.starter.watchmanAttempts[Hub.target]?.outcome != nil }, "the answer")
        unnamed.clock.advance(180)
        XCTAssertEqual(try shown(unnamed).phase, .unconfirmed(session: nil))
        XCTAssertNil(try shown(unnamed).unconfirmedSession)
    }

    // MARK: - Watchman has the session through a target above it

    func testAnArmedParentDoesNotSettleARefusedHandOver() async throws {
        let hub = try await Hub()
        let kept = try await failed(hub, .conflict, code: "taken_back", session: session)
        try hub.publish(armed: true, goal: "The parent's goal", through: parent)
        XCTAssertEqual(try hub.rows().map(\.id), [kept.id], "the typed goal is still here")
        let progress = try shown(hub)
        XCTAssertEqual(progress.phase, .notHanded(session: session, reason: "No", code: "taken_back", isOver: false))
        XCTAssertEqual(progress.detail, "Watchman has this session through target #300, but not with this goal.")
        XCTAssertEqual(progress.retry, .handOver(kept))
        XCTAssertTrue(hub.center.model(sessionID: session).canHandOverKept, "Try again is on")

        await hub.starter.handOverKept(kept)
        let sent = try hub.row(.watchmanHandOver)
        XCTAssertEqual(try shown(hub).phase, .handing(session: session))
        try await hub.answer(sent, .applied)
        try await poll({ (try? hub.rows().isEmpty) == true }, "the tower's answer settles it")
        XCTAssertEqual(try shown(hub).phase, .working(session: session))
    }

    func testAnArmedParentDoesNotSettleAnUnconfirmedHandOver() async throws {
        let hub = try await Hub()
        let kept = try await failed(hub, .outcomeUnknown, session: session)
        try hub.publish(armed: true, goal: "The parent's goal", through: parent)
        XCTAssertEqual(try hub.rows().map(\.id), [kept.id])
        XCTAssertEqual(try shown(hub).phase, .notConfirmed(session: session))
        let model = hub.center.model(sessionID: session)
        hub.starter.openHandOver(model, filledFrom: kept, targetText: "")
        XCTAssertEqual(model.form?.goal, Hub.params.goal)
        XCTAssertEqual(model.form?.purpose, .handOver)
        // Its own arming is this hand-over.
        try hub.publish(armed: true, goal: "Edited on the Mac")
        XCTAssertEqual(try hub.rows(), [])
    }

    func testAnArmedParentIsNotTheHandOverOnItsWay() async throws {
        let hub = try await Hub()
        try await hub.answer(try await hub.start(), .held, session: session)
        try hub.publish(armed: true, goal: "The parent's goal", through: parent)
        XCTAssertEqual(try shown(hub).phase, .handing(session: session))
        try hub.publish(armed: true)
        XCTAssertEqual(try shown(hub).phase, .working(session: session))
    }

    /// The record shows the kept goal: Watchman works to it, whichever target it is armed through.
    func testACoveredSessionWithTheKeptGoalIsHandedOver() async throws {
        for reason in [ActionReason.conflict, .outcomeUnknown] {
            let hub = try await Hub()
            try await failed(hub, reason, code: reason == .conflict ? "stale" : nil, session: session)
            try hub.publish(armed: true, through: parent)
            XCTAssertEqual(try hub.rows(), [], "\(reason)")
            XCTAssertEqual(try shown(hub).phase, .working(session: session))
        }
    }

    // MARK: - New goal…

    /// The next goal of a session is not the goal of a start nobody named.
    func testANewGoalIsNotFilledFromAnUnnamedStart() async throws {
        func kept(_ hub: Hub, orUnnamed: Bool) -> String? {
            hub.starter.keptWatchmanStart(
                forSession: session, target: Hub.targetID, workbench: DemoSeed.acmeID, orUnnamed: orUnnamed)?.id
        }
        let unnamed = try await Hub()
        let row = try await failed(unnamed, .outcomeUnknown, session: nil)
        XCTAssertEqual(kept(unnamed, orUnnamed: true), row.id, "Hand to Watchman")
        XCTAssertNil(kept(unnamed, orUnnamed: false), "New goal…")
        let named = try await Hub()
        let own = try await failed(named, .conflict, code: "taken_back", session: session)
        XCTAssertEqual(kept(named, orUnnamed: false), own.id, "its own")
    }

    // MARK: - The session is over since

    func testASessionThatEndedSinceOffersANewStart() async throws {
        for (reason, code) in [(ActionReason.conflict, "taken_back" as String?), (.outcomeUnknown, nil)] {
            let hub = try await Hub()
            try await failed(hub, reason, code: code, session: session)
            let running = try mirror(
                TerminalSessionState.self, DemoSeed.JSON.session(session, workbench: DemoSeed.acmeID, ["target_id": Hub.targetID]))
            hub.editSessions = { $0.append(running) }
            hub.clock.advance(3_600)
            XCTAssertFalse(try shown(hub).offersNewStart, "it runs")

            let finished = try mirror(
                TerminalSessionState.self,
                DemoSeed.JSON.session(session, workbench: DemoSeed.acmeID, ["live": false, "state_kind": "finished"]))
            hub.editSessions = { $0.append(finished) }
            try assertNewStart(hub, "finished")
            hub.editSessions = { _ in }
            try assertNewStart(hub, "gone from the board")
        }
    }

    private func assertNewStart(_ hub: Hub, _ what: String, line: UInt = #line) throws {
        let progress = try shown(hub)
        XCTAssertTrue(progress.offersNewStart, what, line: line)
        XCTAssertEqual(progress.retry, .newStart, what, line: line)
        XCTAssertEqual(progress.retryTitle, "Start with a new session", what, line: line)
        XCTAssertEqual(progress.detail, "That session is over. Your goal and criteria are saved here.", what, line: line)
        XCTAssertFalse(progress.tellsOfARestart, what, line: line)
        XCTAssertEqual(progress.params, Hub.params, what, line: line)
    }

    /// A session the phone does not have yet is not over.
    func testASessionNotOnThePhoneYetIsNotOver() async throws {
        let hub = try await Hub()
        try await failed(hub, .conflict, code: "taken_back", session: session)
        XCTAssertFalse(try shown(hub).offersNewStart, "its record is on the way")
        hub.clock.advance(3_600)
        XCTAssertFalse(try shown(hub, heartbeatAge: 3_600).offersNewStart, "the tower published nothing since")
        hub.editSessions = { sessions in
            let first = try XCTUnwrap(sessions.firstIndex { $0.workbenchID == DemoSeed.acmeID })
            sessions.remove(at: first)
        }
        XCTAssertFalse(try shown(hub).offersNewStart, "the list is not whole")
    }
}
