import WatchtowerKit
import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// A Watchman start after it was sent (phone Watchman spec §7, screens J, K, L, Q, R): its steps, what a failure half
/// way leaves on the phone, and who removes the kept request.
@MainActor
final class WatchmanStartOutboxTests: XCTestCase {
    private typealias Hub = WatchmanStartHub
    private typealias Phase = WatchmanStartProgress.Phase
    private let session = WatchmanStartHub.sessionID

    private func shown(_ hub: Hub, _ subject: StartSubject = Hub.target) throws -> WatchmanStartProgress {
        try XCTUnwrap(try hub.progress(subject))
    }

    private func states(_ progress: WatchmanStartProgress) -> [StepRow.State] { progress.steps.map(\.state) }

    /// A start whose hand-over the tower refused (screen L).
    @discardableResult
    private func refused(
        _ hub: Hub,
        _ subject: StartSubject = Hub.target,
        code: String? = "taken_back",
        reason: ActionReason = .conflict,
        message: String = "You took this session back",
        params: WatchmanStartParams = Hub.params
    ) async throws -> PendingAction {
        let row = try await hub.start(subject, params: params)
        try await hub.answer(row, .held, session: session)
        try await hub.answer(row, .failed, session: session, code: code, reason: reason, message: message)
        return try XCTUnwrap(try hub.rows().first { $0.id == row.id })
    }

    /// The tower restarted: `outcome_unknown`, with the session when it knew one (Q, else R).
    @discardableResult
    private func restarted(_ hub: Hub, _ subject: StartSubject = Hub.target, session: Int64?) async throws -> PendingAction {
        let row = try await hub.start(subject)
        try await hub.answer(row, .failed, session: session, reason: .outcomeUnknown, message: "The tower restarted")
        return try XCTUnwrap(try hub.rows().first { $0.id == row.id })
    }

    private func params(_ row: PendingAction) throws -> WatchmanStartParams {
        try WatchmanStartParams(wireParams: row.action.params)
    }

    // MARK: - The steps (J, K)

    func testProgressStepsFollowTheEchoes() async throws {
        let hub = try await Hub()
        let row = try await hub.start()
        XCTAssertEqual(try shown(hub).phase, .sent)
        XCTAssertEqual(try shown(hub).steps.map(\.title), [
            "Sent to your tower", "Session started", "Handing to Watchman", "Watchman works on it"
        ])
        try await hub.answer(row, .received)
        XCTAssertEqual(try shown(hub).phase, .received)
        try await hub.answer(row, .held, session: session)
        XCTAssertEqual(try shown(hub).phase, .handing(session: session))
        XCTAssertEqual(states(try shown(hub)), [.done, .done, .current, .todo])
        XCTAssertEqual(try shown(hub).detail, "You can leave this screen.")
        try await hub.answer(row, .applied, session: session)
        try await poll({ hub.starter.watchmanAttempts[Hub.target]?.outcome != nil }, "the answer")
        XCTAssertEqual(try shown(hub).phase, .handedOver(session: session))
        try hub.publish(armed: true)
        XCTAssertEqual(try shown(hub).phase, .working(session: session))
        XCTAssertEqual(states(try shown(hub)), [.done, .done, .done, .done])
        XCTAssertTrue(try shown(hub).isWorking)
    }

    /// The launch took over 30 s: `held` names no session, and two steps turn on together.
    func testAHeldWithoutASessionTurnsTwoStepsOnTogether() async throws {
        let hub = try await Hub()
        let row = try await hub.start()
        try await hub.answer(row, .held)
        XCTAssertEqual(try shown(hub).phase, .received)
        let before = states(try shown(hub)).filter { $0 == .done }.count
        try await hub.answer(row, .applied, session: session)
        try await poll({ hub.starter.watchmanAttempts[Hub.target]?.outcome != nil }, "the answer")
        XCTAssertEqual(states(try shown(hub)).filter { $0 == .done }.count, before + 2)
    }

    /// Mockup K: the tower is away, and the start waits in the queue; after 24 h without any answer nothing started.
    func testWatchmanStartWaitsForTheTower() async throws {
        let hub = try await Hub()
        let row = try await hub.start()
        let away = try XCTUnwrap(try hub.progress(heartbeatAge: 3_600))
        XCTAssertEqual(away.phase, .sent)
        XCTAssertTrue(away.waitsForMac)
        XCTAssertEqual(away.steps.first?.title, "Sent — waits for your tower")
        XCTAssertEqual(away.detail, SessionStartText.leaveHint)
        XCTAssertFalse(try shown(hub).waitsForMac, "the tower is back")
        try await hub.giveUp(row, after: .pending)
        XCTAssertEqual(try shown(hub).phase, .notStarted)
        XCTAssertNil(hub.starter.keptWatchmanStart(for: Hub.target))
    }

    func testAnExpiredStartStartedNothing() async throws {
        let hub = try await Hub()
        let row = try await hub.start()
        try await hub.answer(row, .expired, reason: .expired, message: "Older than a day")
        XCTAssertEqual(try shown(hub).phase, .notStarted)
        XCTAssertFalse(try shown(hub).isKept)
    }

    /// The tower took the start and its board does not show it within 180 s: not confirmed, and no second start is offered.
    func testWatchmanStartUnconfirmedAfterTheWait() async throws {
        let hub = try await Hub()
        let row = try await hub.start()
        try await hub.answer(row, .applied, session: session)
        try await poll({ hub.starter.watchmanAttempts[Hub.target]?.outcome != nil }, "the answer")
        hub.clock.advance(179)
        XCTAssertEqual(try shown(hub).phase, .handedOver(session: session))
        hub.clock.advance(1)
        XCTAssertEqual(try shown(hub).phase, .unconfirmed(session: session))
        XCTAssertEqual(try shown(hub).detail, SessionStartText.checkOnTower)
        try hub.publish(armed: true)
        XCTAssertEqual(try shown(hub).phase, .working(session: session), "the record came after all")
    }

    func testHandOverWarningIsShown() async throws {
        let hub = try await Hub()
        let row = try await hub.start()
        let warning = "Watchman is switched off on this project"
        try await hub.answer(row, .applied, session: session, more: ["warning": .string(warning)])
        try await poll({ hub.starter.watchmanAttempts[Hub.target]?.outcome != nil }, "the answer")
        XCTAssertEqual(try shown(hub).warning, warning)
    }

    // MARK: - The tower restarted (Q, R)

    func testRestartOffersTheFilledHandOver() async throws {
        let hub = try await Hub()
        let row = try await hub.start()
        try await hub.answer(row, .held, session: session)
        try await hub.answer(row, .failed, session: session, reason: .outcomeUnknown, message: "The tower restarted")
        let progress = try shown(hub)
        XCTAssertEqual(progress.phase, .notConfirmed(session: session))
        XCTAssertEqual(progress.detail, "Your tower restarted before it confirmed the hand-over.")
        XCTAssertEqual(progress.retryTitle, "Hand to Watchman")
        XCTAssertTrue(progress.opensSheet)
        XCTAssertFalse(progress.offersNewStart)
        try assertFilledSheet(hub, progress.params)
    }

    /// The hand-over had happened: the armed record finishes the start.
    func testRestartAfterTheHandOverShowsItDone() async throws {
        for afterRelaunch in [false, true] {
            let hub = try await Hub()
            try await restarted(hub, session: session)
            if afterRelaunch { try await hub.relaunch() }
            try hub.publish(armed: true)
            XCTAssertEqual(try shown(hub).phase, .working(session: session))
            XCTAssertEqual(try hub.rows(), [], "nothing is left to retry")
        }
    }

    func testRestartWithoutHeldStillHasTheSession() async throws {
        let hub = try await Hub()
        let row = try await hub.start()
        try await hub.relaunch()
        try await hub.answer(row, .failed, session: session, reason: .outcomeUnknown, message: "The tower restarted")
        XCTAssertEqual(try shown(hub).phase, .notConfirmed(session: session))
    }

    func testRestartWithoutASessionShowsTheList() async throws {
        let hub = try await Hub()
        try await restarted(hub, session: nil)
        let progress = try shown(hub)
        XCTAssertEqual(progress.phase, .mayHaveStarted)
        XCTAssertEqual(progress.detail, "Your tower restarted during the start. Look in the sessions before you start again.")
        XCTAssertNil(progress.retryTitle, "a second start may run a second session")
        XCTAssertNil(progress.sessionID)
        XCTAssertTrue(progress.needsOwner)
    }

    /// The owner finds that session in the list: its shield opens the sheet with the goal of the start.
    func testShieldSheetIsFilledFromTheKeptRequest() async throws {
        let hub = try await Hub()
        let kept = try await restarted(hub, session: nil)
        func row(_ target: Int64?) -> String? {
            hub.starter.keptWatchmanStart(forSession: session, target: target, workbench: DemoSeed.acmeID)?.id
        }
        XCTAssertEqual(row(Hub.targetID), kept.id)
        XCTAssertNil(row(433), "a session on another target")
        XCTAssertNil(row(nil))
        try assertFilledSheet(hub, try params(kept))
        // Handed over by hand: the record of the same target and goal settles the start nobody named.
        try hub.publish(armed: true, goal: "Another goal")
        XCTAssertEqual(try hub.rows().count, 1, "another goal is another hand-over")
        try hub.publish(armed: true)
        XCTAssertEqual(try hub.rows(), [])
    }

    private func assertFilledSheet(_ hub: Hub, _ kept: WatchmanStartParams, line: UInt = #line) throws {
        try hub.publish(armed: false, goal: nil)
        let model = hub.center.model(sessionID: session)
        model.openHandOver(targetText: "Another text", kept: kept)
        let form = try XCTUnwrap(model.form, line: line)
        XCTAssertEqual(form.goal, Hub.params.goal, line: line)
        XCTAssertEqual(form.criteria.map(\.text), Hub.params.criteria, line: line)
        XCTAssertEqual(form.draft, .none, "no draft over the owner's goal", line: line)
        XCTAssertEqual(try hub.rows(.watchmanGoalDraft), [], line: line)
    }

    // MARK: - Try again (L)

    func testTryAgainSendsOnlyTheHandOver() async throws {
        let hub = try await Hub()
        let kept = try await refused(hub)
        let progress = try shown(hub)
        XCTAssertEqual(
            progress.phase, .notHanded(session: session, reason: "You took this session back", code: "taken_back", isOver: false))
        XCTAssertEqual(progress.retryTitle, "Try again")
        XCTAssertFalse(progress.opensSheet)
        hub.clock.advance(5)
        await hub.starter.handOverKept(kept)
        await hub.starter.handOverKept(kept)
        let sent = try hub.rows(.watchmanHandOver)
        XCTAssertEqual(sent.count, 1, "two taps, one hand-over")
        XCTAssertEqual(sent.first?.action.entityID, "500")
        let params = try WatchmanHandOverParams(wireParams: try XCTUnwrap(sent.first).action.params)
        XCTAssertEqual(params, WatchmanHandOverParams(kept: Hub.params, targetID: Hub.targetID))
        XCTAssertEqual(try hub.rows().count, 1, "never a second start")
        XCTAssertEqual(try shown(hub).phase, .handing(session: session))
    }

    /// A conflict the owner settles in the sheet opens it, filled; any other refusal sends the same hand-over again.
    func testStaleOpensTheFilledSheet() async throws {
        for code in ["stale", "merge_unset", "reviews_unset", "reviews_changed"] {
            let hub = try await Hub()
            try await refused(hub, code: code)
            let progress = try shown(hub)
            XCTAssertTrue(progress.opensSheet, code)
            try assertFilledSheet(hub, progress.params)
        }
        let hub = try await Hub()
        try await refused(hub, code: nil, reason: .deviceNotAllowed)
        XCTAssertFalse(try shown(hub).opensSheet)
    }

    /// The session is over: only a new start helps, filled with the kept goal.
    func testSessionGoneOffersANewFilledStart() async throws {
        for (code, reason) in [("finished", ActionReason.conflict), ("not_found", .notFound), (nil, .notFound)] {
            let hub = try await Hub()
            let kept = try await refused(hub, code: code, reason: reason, message: "That session is over")
            let progress = try shown(hub)
            XCTAssertTrue(progress.offersNewStart)
            XCTAssertEqual(progress.retryTitle, "Start with a new session")
            XCTAssertEqual(progress.place(followed: nil, forWatchman: true, startsAnew: true), .form)
            let form = hub.forms.make(workbenchID: DemoSeed.acmeID, targetID: Hub.targetID)
            form.fill(from: progress.params)
            XCTAssertEqual(form.form?.goal, Hub.params.goal)
            let filled = try XCTUnwrap(form.params(brief: progress.params.brief, uploadIDs: []))
            let next = try await hub.start(params: filled)
            XCTAssertNotEqual(next.id, kept.id)
            XCTAssertEqual(try hub.rows().map(\.id), [next.id], "the new start replaces the kept one")
        }
    }

    // MARK: - The app was killed

    func testWatchmanStartRebuiltAfterRelaunch() async throws {
        let hub = try await Hub()
        let row = try await hub.start()
        try await hub.relaunch()
        XCTAssertNil(hub.starter.watchmanAttempts[Hub.target])
        XCTAssertEqual(try shown(hub).phase, .sent)
        XCTAssertEqual(try shown(hub).params, Hub.params)
        try await hub.answer(row, .held, session: session)
        try await hub.relaunch()
        XCTAssertEqual(try shown(hub).phase, .handing(session: session))
        try await hub.answer(row, .applied, session: session)
        try await poll({ hub.starter.watchmanAttempts[Hub.target] != nil }, "rebuilt from the echo")
        XCTAssertEqual(try shown(hub).phase, .handedOver(session: session))
        XCTAssertEqual(try shown(hub).params, Hub.params)
    }

    func testFailedHandOverSurvivesRelaunch() async throws {
        let screens: [(Hub) async throws -> Phase] = [
            { hub in
                try await self.refused(hub)
                return .notHanded(session: self.session, reason: "You took this session back", code: "taken_back", isOver: false)
            },
            { hub in
                try await self.restarted(hub, session: self.session)
                return .notConfirmed(session: self.session)
            },
            { hub in
                try await self.restarted(hub, session: nil)
                return .mayHaveStarted
            }
        ]
        for screen in screens {
            let hub = try await Hub()
            let phase = try await screen(hub)
            try await hub.relaunch()
            let progress = try shown(hub)
            XCTAssertEqual(progress.phase, phase)
            XCTAssertEqual(progress.params, Hub.params, "the goal, the criteria and the choices are back")
            XCTAssertTrue(progress.isKept)
            XCTAssertEqual(progress.place(followed: nil, forWatchman: true, startsAnew: false), .screen)
            XCTAssertEqual(progress.place(followed: nil, forWatchman: false, startsAnew: false), .panel)
        }
    }

    /// Killed after Try again was sent: only the hand-over's own answer, or the armed record, removes the kept goal.
    func testKeptGoalGoesOnlyAfterTheHandOver() async throws {
        let hub = try await Hub()
        await hub.starter.handOverKept(try await refused(hub))
        try await hub.relaunch()
        XCTAssertEqual(try hub.rows().count, 1)
        XCTAssertEqual(try shown(hub).phase, .handing(session: session))
        let first = try hub.row(.watchmanHandOver)
        try await hub.answer(first, .failed, code: "stale", reason: .conflict, message: "The goal changed")
        XCTAssertEqual(try hub.rows().count, 1, "a refused hand-over keeps the goal")
        XCTAssertEqual(
            try shown(hub).phase, .notHanded(session: session, reason: "The goal changed", code: "stale", isOver: false),
            "the newest refusal shows")
        await hub.starter.handOverKept(try hub.row())
        let second = try hub.row(.watchmanHandOver)
        XCTAssertNotEqual(second.id, first.id)
        try await hub.answer(second, .applied, more: ["warning": .string("Watchman is slow today")])
        try await poll({ (try? hub.rows().isEmpty) == true }, "the kept goal removed")
        XCTAssertEqual(try shown(hub).phase, .handedOver(session: session))
        XCTAssertEqual(try shown(hub).warning, "Watchman is slow today")
        try hub.publish(armed: true)
        XCTAssertEqual(try shown(hub).phase, .working(session: session))
    }

    // MARK: - Beside other starts

    private func ordinary(brief: String? = nil) -> SessionStartParams {
        SessionStartParams(workbenchID: DemoSeed.acmeID, mode: .new, planFirst: false, bringForward: false, brief: brief)
    }

    func testOrdinaryStartKeepsTheTypedGoal() async throws {
        let hub = try await Hub()
        let kept = try await refused(hub)
        let started = try await hub.starter.start(targetID: Hub.targetID, params: ordinary())
        XCTAssertTrue(started, "a failed Watchman start does not stop an ordinary one")
        XCTAssertEqual(try hub.rows().map(\.id), [kept.id])
        try hub.starter.clear(Hub.target)
        XCTAssertEqual(try hub.rows().map(\.id), [kept.id], "opening the session keeps the goal")
        await hub.starter.dismissWatchmanStart(actionID: kept.id)
        XCTAssertEqual(try hub.rows(), [])
        XCTAssertNil(try hub.progress())
    }

    /// A start that ran nothing is not kept: it goes with the form's.
    func testClearRemovesARefusalThatStartedNothing() async throws {
        let hub = try await Hub()
        let row = try await hub.start()
        try await hub.answer(row, .failed, reason: .deviceNotAllowed, message: "This phone may not start sessions")
        XCTAssertEqual(try shown(hub).phase, .notStarted)
        XCTAssertEqual(try shown(hub).refusal, "This phone may not start sessions")
        try hub.starter.clear(Hub.target)
        XCTAssertEqual(try hub.rows(), [])
    }

    func testOneStartPerTargetForBothKinds() async throws {
        let watchmanFirst = try await Hub()
        try await watchmanFirst.start()
        let refused = try await watchmanFirst.starter.start(targetID: Hub.targetID, params: ordinary())
        XCTAssertFalse(refused)
        XCTAssertEqual(try watchmanFirst.rows(.sessionStart), [])
        let other = try await watchmanFirst.starter.start(targetID: 433, params: ordinary())
        XCTAssertTrue(other, "another target is free")

        let ordinaryFirst = try await Hub()
        let sent = try await ordinaryFirst.starter.start(targetID: Hub.targetID, params: ordinary())
        XCTAssertTrue(sent)
        await ordinaryFirst.starter.startWatchman(Hub.target, params: Hub.params)
        XCTAssertEqual(try ordinaryFirst.rows(), [])

        // The same without a target, one per workbench, also after a relaunch.
        try await watchmanFirst.start(Hub.untargeted)
        try await watchmanFirst.relaunch()
        await watchmanFirst.starter.startWatchman(Hub.untargeted, params: Hub.params)
        XCTAssertEqual(try watchmanFirst.rows().filter { $0.entityRecordName == nil }.count, 1)
        let second = try await watchmanFirst.starter.startUntargeted(params: ordinary(brief: "Fix the header"))
        XCTAssertFalse(second)
    }

    // MARK: - Where a kept start shows

    func testKeptRequestOfAGoneTargetIsInNewSession() async throws {
        let hub = try await Hub()
        let kept = try await refused(hub)
        XCTAssertNil(hub.starter.keptWatchmanStart(for: Hub.untargeted), "the board is not on the phone: not moved")
        try await hub.hydrateBoard()
        XCTAssertEqual(hub.starter.keptWatchmanStart(for: Hub.target)?.id, kept.id)
        XCTAssertNil(hub.starter.keptWatchmanStart(for: Hub.untargeted), "still on the board")
        XCTAssertNil(try hub.progress(Hub.untargeted))

        let gone = try await Hub()
        let orphan = try await refused(gone)
        try await gone.hydrateBoard(gone: [Hub.targetID])
        XCTAssertEqual(gone.starter.keptWatchmanStart(for: Hub.untargeted)?.id, orphan.id)
        XCTAssertNil(gone.starter.keptWatchmanStart(for: .untargeted(workbenchID: 99)))
        gone.starter.forgetWatchmanStart(actionID: orphan.id)
        let shown = try XCTUnwrap(try gone.progress(Hub.untargeted))
        XCTAssertEqual(shown.actionID, orphan.id)
        XCTAssertEqual(shown.place(followed: nil, forWatchman: false, startsAnew: false), .panel, "the form stays usable")
    }

    /// A closed target that is still on the board keeps its start.
    func testKeptRequestOfADoneTargetStaysOnIt() async throws {
        let hub = try await Hub()
        let done = StartSubject.target(422)
        let kept = try await refused(hub, done)
        try await hub.hydrateBoard()
        XCTAssertEqual(hub.starter.keptWatchmanStart(for: done)?.id, kept.id)
        XCTAssertNil(hub.starter.keptWatchmanStart(for: Hub.untargeted))
    }

    func testSeveralKeptRequestsShowTheNewestFirst() async throws {
        let hub = try await Hub()
        let gone = try await refused(hub)
        hub.clock.advance(60)
        let own = try await restarted(hub, Hub.untargeted, session: nil)
        try await hub.hydrateBoard(gone: [Hub.targetID])
        try await hub.relaunch()
        XCTAssertEqual(try shown(hub, Hub.untargeted).actionID, own.id)
        await hub.starter.dismissWatchmanStart(actionID: own.id)
        XCTAssertEqual(try shown(hub, Hub.untargeted).actionID, gone.id, "Dismiss shows the next")

        hub.clock.advance(60)
        let again = try await restarted(hub, Hub.untargeted, session: nil)
        hub.clock.advance(60)
        let new = try await hub.start(Hub.untargeted)
        XCTAssertEqual(Set(try hub.rows().map(\.id)), [gone.id, new.id], "a new start removes only the own one")
        XCTAssertFalse(try hub.rows().contains { $0.id == again.id })
    }

    // MARK: - A day without a final answer

    func testAnsweredStartWithoutAResultHasNoTryAgain() async throws {
        let silent = try await Hub()
        try await silent.giveUp(try await silent.start(), after: .received)
        XCTAssertEqual(try shown(silent).phase, .mayHaveStarted)
        XCTAssertNil(try shown(silent).retryTitle)
        XCTAssertTrue(try shown(silent).isKept)

        let named = try await Hub()
        try await named.giveUp(try await named.start(), after: .held, session: session)
        let progress = try shown(named)
        XCTAssertEqual(progress.phase, .notConfirmed(session: session))
        XCTAssertNotEqual(progress.retryTitle, "Try again")
        XCTAssertTrue(progress.opensSheet)

        let started = try await named.starter.start(targetID: Hub.targetID, params: ordinary())
        XCTAssertTrue(started)
        XCTAssertEqual(try params(try named.row()).goal, Hub.params.goal, "an ordinary start keeps the row and the goal")
    }
}
