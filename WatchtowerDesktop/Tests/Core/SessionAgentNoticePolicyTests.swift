import XCTest
import WatchtowerCore

final class SessionAgentNoticePolicyTests: XCTestCase {
    private func agentStatus(
        _ id: Int64,
        _ state: SessionSwitcherPresentation.State,
        at: String?,
        workbench: Int64? = 7,
        name: String? = "acme",
        title: String = "Release work",
        summary: String = "",
        finishedAt: String? = nil
    ) -> SessionAgentStatus {
        SessionAgentStatus(sessionID: id, workbenchID: workbench, workbenchName: name, title: title, state: state, at: at,
                           finishSummary: summary, finishedAt: finishedAt)
    }

    private func statusMap(_ statuses: SessionAgentStatus...) -> [Int64: SessionAgentStatus] {
        Dictionary(uniqueKeysWithValues: statuses.map { ($0.sessionID, $0) })
    }

    private func postedNotices(_ actions: [SessionAgentNoticePolicy.Action]) -> [SessionAgentNoticePolicy.Notice] {
        actions.compactMap { if case let .post(notice) = $0 { notice } else { nil } }
    }

    /// PROJ-11: each turn end or approval of this run is announced once;
    /// repeated polls of the same stamp stay silent. A turn end without an
    /// ask is "stopped", never "waiting for you" (§4b).
    func testProj11_OneNoticePerTransition() {
        var policy = SessionAgentNoticePolicy()
        XCTAssertEqual(policy.update(statusMap(agentStatus(1, .live(.working), at: "t1")), canPost: true), [])
        let first = policy.update(statusMap(agentStatus(1, .live(.stopped), at: "t2")), canPost: true)
        XCTAssertEqual(first, [.post(.init(sessionID: 1, workbenchID: 7, title: "Release work is idle",
                                           body: "acme", kind: .agentSessionStopped))])
        XCTAssertEqual(first.first.flatMap { postedNotices([$0]).first?.identifier }, "workbench-session-1")
        for _ in 0..<3 {
            XCTAssertEqual(policy.update(statusMap(agentStatus(1, .live(.stopped), at: "t2")), canPost: true), [],
                           "a repeat poll of the same transition is silent")
        }
        let approval = policy.update(statusMap(agentStatus(1, .live(.needsApproval), at: "t3")), canPost: true)
        XCTAssertEqual(postedNotices(approval).map(\.title), ["Release work needs approval"],
                       "waiting → approval is a new transition")
        XCTAssertEqual(policy.update(statusMap(agentStatus(1, .live(.needsApproval), at: "t3")), canPost: true), [])

        // Background agents (spec 2026-10-10-session-background-agents §5.3):
        // never announced; the stop after them is, once.
        var background = SessionAgentNoticePolicy()
        _ = background.update(statusMap(agentStatus(2, .live(.working), at: "t0")), canPost: true)
        XCTAssertEqual(background.update(statusMap(agentStatus(2, .live(.background), at: "t1")), canPost: true), [],
                       "working → background posts nothing")
        XCTAssertEqual(postedNotices(background.update(statusMap(agentStatus(2, .live(.stopped), at: "t1")),
                                                       canPost: true)).map(\.title),
                       ["Release work is idle"], "background → stopped: one notice")

        var alone = SessionAgentNoticePolicy()
        XCTAssertEqual(alone.update(statusMap(agentStatus(3, .live(.background, backgroundAgents: 2), at: "t1")),
                                    canPost: true), [], "background alone posts nothing")

        var withdrawn = SessionAgentNoticePolicy()
        XCTAssertEqual(postedNotices(withdrawn.update(statusMap(agentStatus(4, .live(.stopped), at: "t1")),
                                                      canPost: true)).count, 1)
        XCTAssertEqual(withdrawn.update(statusMap(agentStatus(4, .live(.background), at: "t2")), canPost: true),
                       [.withdraw(identifier: "workbench-session-4")], "background withdraws the stopped banner")

        // Ready to check (#534): never announced — the ask's own notice
        // did — and it withdraws a delivered stopped banner.
        let ready = SessionSwitcherPresentation.State.live(.readyToCheck, openAsks: 1, openQuestionAsks: 0)
        var checked = SessionAgentNoticePolicy()
        XCTAssertEqual(postedNotices(checked.update(statusMap(agentStatus(5, .live(.stopped), at: "t1")),
                                                    canPost: true)).count, 1)
        XCTAssertEqual(checked.update(statusMap(agentStatus(5, ready, at: "t2")), canPost: true),
                       [.withdraw(identifier: "workbench-session-5")], "stopped → ready withdraws, posts nothing")
        XCTAssertEqual(checked.update(statusMap(agentStatus(5, ready, at: "t2")), canPost: true), [])
        XCTAssertEqual(postedNotices(checked.update(statusMap(agentStatus(5, .live(.stopped), at: "t3")),
                                                    canPost: true)).map(\.title),
                       ["Release work is idle"], "ready → stopped (asks answered, turn over): one notice")

        // A row shaped like a check filed, then `finish_session` (seeded:
        // finished_at set, this run's Stop after it, one open check) resolves
        // to ready to check, not finished, and the policy posts no finished
        // notice for it — the ask's own notice (WorkbenchNotificationPolicy,
        // not exercised here) is the only one.
        var finishing = SessionAgentNoticePolicy()
        let finished = finishedWithACheck(id: 6)
        XCTAssertEqual(finished.state.kind, .readyToCheck, "a finished row with only a check open reads ready to check")
        XCTAssertNotNil(finished.finishedAt, "the finish path ran: finished_at is set")
        _ = finishing.update(statusMap(agentStatus(6, .live(.working), at: "t1")), canPost: true)
        XCTAssertEqual(finishing.update(statusMap(finished), canPost: true), [],
                       "a check filed then finish: no finished notice")
    }

    /// The status of a live session seeded as if its agent filed one check,
    /// called `finish_session` (finished_at) and ended its turn (a stored
    /// `waiting` of this run): a hand-built `SessionAgentStateRow` resolved
    /// through `SessionAgentStatus.resolve`, as the app resolves the rows it
    /// reads (no database, no hook).
    private func finishedWithACheck(id: Int64) -> SessionAgentStatus {
        let started = Date().addingTimeInterval(-600)
        let formatter = ISO8601DateFormatter()
        formatter.formatOptions = [.withInternetDateTime, .withFractionalSeconds]
        let finishedAt = formatter.string(from: started.addingTimeInterval(5))
        let stoppedAt = formatter.string(from: started.addingTimeInterval(6))
        let row = SessionAgentStateRow(
            id: id, projectID: 7, title: "Release work", agentState: "waiting", agentStateAt: stoppedAt,
            workbenchName: "acme", finishedAt: finishedAt, finishSummary: "Done", openAsks: 1, oldestOpenAskID: 9,
            openQuestionAsks: 0
        )
        let resolved = SessionAgentStatus.resolve([row], liveIDs: [id], startedAt: [id: started], now: Date())
        guard let status = resolved[id] else {
            XCTFail("the row resolves")
            return agentStatus(id, .live(.notStarted), at: nil)
        }
        return status
    }

    /// The background Stop's stamp is never announced while agents run; when
    /// the grace expires the same stamp reads stopped and is announced once.
    func testProj11_BackgroundIsNeverAnnouncedTheStopAfterOnce() {
        var policy = SessionAgentNoticePolicy()
        for agents in [2, 1, 1, 0] {
            XCTAssertEqual(policy.update(statusMap(agentStatus(1, .live(.background, backgroundAgents: agents), at: "t1")),
                                         canPost: true), [], "background with \(agents) agents")
        }
        XCTAssertEqual(postedNotices(policy.update(statusMap(agentStatus(1, .live(.stopped), at: "t1")),
                                                   canPost: true)).map(\.title),
                       ["Release work is idle"], "the grace expired: stopped@t1 once")
        XCTAssertEqual(policy.update(statusMap(agentStatus(1, .live(.stopped), at: "t1")), canPost: true), [])
        XCTAssertEqual(policy.update(statusMap(agentStatus(1, .live(.working), at: "t2")), canPost: true),
                       [.withdraw(identifier: "workbench-session-1")], "main wakes")
        XCTAssertEqual(postedNotices(policy.update(statusMap(agentStatus(1, .live(.stopped), at: "t2")),
                                                   canPost: true)).count, 1, "the next stop: one more")
    }

    func testBackToWorkingWithdrawsAndANextWaitNotifiesAgain() {
        var policy = SessionAgentNoticePolicy()
        _ = policy.update(statusMap(agentStatus(1, .live(.stopped), at: "t1")), canPost: true)
        XCTAssertEqual(policy.update(statusMap(agentStatus(1, .live(.working), at: "t2")), canPost: true),
                       [.withdraw(identifier: "workbench-session-1")])
        XCTAssertEqual(policy.update(statusMap(agentStatus(1, .live(.working), at: "t2")), canPost: true), [], "withdrawn once")
        XCTAssertEqual(postedNotices(policy.update(statusMap(agentStatus(1, .live(.stopped), at: "t3")), canPost: true)).count, 1)
    }

    /// Spec review is no notice (D3): the owner is not asked yet.
    func testSpecReviewPostsNothing() {
        let loop = SessionSwitcherPresentation.State.live(.specReview, specReviewRound: 1)
        func posted(
            _ policy: inout SessionAgentNoticePolicy, _ state: SessionSwitcherPresentation.State, _ at: String
        ) -> [SessionAgentNoticePolicy.Notice] {
            postedNotices(policy.update(statusMap(agentStatus(1, state, at: at)), canPost: true))
        }
        var fromWorking = SessionAgentNoticePolicy()
        _ = posted(&fromWorking, .live(.working), "t0")
        XCTAssertEqual(posted(&fromWorking, loop, "t1"), [], "working → spec review")
        XCTAssertEqual(posted(&fromWorking, .live(.working), "t2"), [], "spec review → working")
        var fromStopped = SessionAgentNoticePolicy()
        _ = posted(&fromStopped, .live(.stopped), "t1")
        XCTAssertEqual(posted(&fromStopped, loop, "t2"), [], "stopped → spec review")
    }

    func testNotLiveWithdraws() {
        var policy = SessionAgentNoticePolicy()
        _ = policy.update(statusMap(agentStatus(1, .live(.needsApproval), at: "t1"), agentStatus(2, .live(.working), at: "t1")), canPost: true)
        XCTAssertEqual(policy.update(statusMap(agentStatus(2, .live(.working), at: "t1")), canPost: true),
                       [.withdraw(identifier: "workbench-session-1")])
        XCTAssertEqual(policy.update([:], canPost: true), [], "a working session leaves nothing to withdraw")
    }

    func testFirstSightOfASessionAlreadyWaitingNotifies() {
        var policy = SessionAgentNoticePolicy()
        let actions = policy.update(statusMap(agentStatus(4, .live(.stopped), at: "t9", title: "Docs")), canPost: true)
        XCTAssertEqual(postedNotices(actions).map(\.title), ["Docs is idle"])
    }

    func testATransitionSeenWhilePostingIsBlockedIsNotReplayed() {
        var policy = SessionAgentNoticePolicy()
        XCTAssertEqual(policy.update(statusMap(agentStatus(1, .live(.stopped), at: "t1")), canPost: false), [])
        XCTAssertEqual(policy.update(statusMap(agentStatus(1, .live(.stopped), at: "t1")), canPost: true), [],
                       "the app deactivating later does not replay it")
        XCTAssertEqual(postedNotices(policy.update(statusMap(agentStatus(1, .live(.needsApproval), at: "t2")), canPost: true)).count, 1)
    }

    func testStandaloneOrUnknownWorkbenchNeverNotifies() {
        var policy = SessionAgentNoticePolicy()
        let actions = policy.update(statusMap(
            agentStatus(1, .live(.stopped), at: "t1", workbench: nil, name: nil),
            agentStatus(2, .live(.needsApproval), at: "t1", workbench: 9, name: nil)
        ), canPost: true)
        XCTAssertEqual(actions, [])
    }

    func testLeftoverBannersAreOnlyOurSessionIdentifiers() {
        let delivered = [
            "workbench-session-12", "workbench-session-3", "workbench-session-", "workbench-session-x",
            "workbench-question-12", "meeting-reminder-1", "voice-label-12"
        ]
        XCTAssertEqual(SessionAgentNoticePolicy.noticeIdentifiers(in: delivered),
                       ["workbench-session-12", "workbench-session-3"])
        XCTAssertEqual(SessionAgentNoticePolicy.identifier(sessionID: 12), "workbench-session-12")
    }

    func testPlainRunningNeverNotifies() {
        var policy = SessionAgentNoticePolicy()
        XCTAssertEqual(policy.update(statusMap(agentStatus(1, .live(.running), at: nil)), canPost: true), [])
    }

    func testAnErrorAndAFinishAreAnnouncedWithTheirBodies() {
        var policy = SessionAgentNoticePolicy()
        let failed = policy.update(statusMap(agentStatus(1, .live(.failed, error: "rate_limit"), at: "t1")), canPost: true)
        XCTAssertEqual(postedNotices(failed), [.init(sessionID: 1, workbenchID: 7, title: "Release work hit an error",
                                                     body: "Error: rate limit", kind: .agentSessionFailed)])
        _ = policy.update(statusMap(agentStatus(1, .live(.working), at: "t2")), canPost: true)
        let finished = policy.update(statusMap(agentStatus(
            1, .live(.finished), at: "t3", summary: "  Shipped the parser.\nTests pass."
        )), canPost: true)
        XCTAssertEqual(postedNotices(finished).map(\.title), ["Release work finished"])
        XCTAssertEqual(postedNotices(finished).map(\.body), ["Shipped the parser."], "the summary's first line")
        XCTAssertEqual(postedNotices(finished).first?.identifier, "workbench-session-1")

        var unknown = SessionAgentNoticePolicy()
        XCTAssertEqual(postedNotices(unknown.update(statusMap(agentStatus(2, .live(.failed), at: "t1")), canPost: true))
            .map(\.body), ["Stopped on an error"])
    }

    func testAFinishWithOpenAsksSaysHowManyWait() {
        for (asks, body) in [(1, "1 ask waiting for you"), (3, "3 asks waiting for you")] {
            var policy = SessionAgentNoticePolicy()
            let actions = policy.update(statusMap(agentStatus(
                1, .live(.finished, openAsks: asks, oldestAskID: 12), at: "t1", summary: "Done"
            )), canPost: true)
            XCTAssertEqual(postedNotices(actions).map(\.body), [body])
        }
    }

    /// The ask itself was announced (`askOpened`): waiting on it, or working
    /// with it open, is no state notice — and leaves no banner behind.
    func testWaitingOnAnAskOrWorkingWithAsksPostsNoStateNotice() {
        var policy = SessionAgentNoticePolicy()
        XCTAssertEqual(policy.update(statusMap(agentStatus(1, .live(.waitingOnAsk, openAsks: 1, oldestAskID: 4), at: "t1"),
                                               agentStatus(2, .live(.working, openAsks: 2, oldestAskID: 5), at: "t1")),
                                     canPost: true), [])
        _ = policy.update(statusMap(agentStatus(1, .live(.stopped), at: "t2")), canPost: true)
        XCTAssertEqual(policy.update(statusMap(agentStatus(1, .live(.waitingOnAsk, openAsks: 1), at: "t3")), canPost: true),
                       [.withdraw(identifier: "workbench-session-1")])
    }

    /// A closed session's finished or ask state is drawn as a ring, never
    /// announced; a session leaving the live set takes its banner away.
    func testANotLiveSessionIsNeverAnnouncedAndWithdraws() {
        var policy = SessionAgentNoticePolicy()
        let closed = SessionSwitcherPresentation.State(kind: .finished, live: false)
        XCTAssertEqual(policy.update(statusMap(agentStatus(1, closed, at: nil, summary: "Done")), canPost: true), [])
        _ = policy.update(statusMap(agentStatus(2, .live(.finished), at: "t1", summary: "Done")), canPost: true)
        XCTAssertEqual(policy.update(statusMap(agentStatus(2, SessionSwitcherPresentation.State(kind: .finished, live: false),
                                                           at: nil, summary: "Done")), canPost: true),
                       [.withdraw(identifier: "workbench-session-2")])
    }

    /// A finished session restarted reads finished with no hook of the new
    /// run: no new transition.
    func testAFinishWithoutAHookOfThisRunIsNotAnnounced() {
        var policy = SessionAgentNoticePolicy()
        XCTAssertEqual(policy.update(statusMap(agentStatus(1, .live(.finished), at: nil, summary: "Done")), canPost: true), [])
    }

    /// The answer to the session's last ask turns "waiting on an ask" into
    /// "stopped" at the same stamp: a new transition.
    func testAnAnsweredAskAtThePromptIsANewTransition() {
        var policy = SessionAgentNoticePolicy()
        _ = policy.update(statusMap(agentStatus(1, .live(.waitingOnAsk, openAsks: 1), at: "t1")), canPost: true)
        XCTAssertEqual(postedNotices(policy.update(statusMap(agentStatus(1, .live(.stopped), at: "t1")), canPost: true))
            .map(\.title), ["Release work is idle"])
    }

    /// Ask #1217 (board #1712): background shells alone never hold the
    /// turn-end notice back — it posts at the turn end, once; the shells'
    /// end at the same stamp is no second notice, the next turn end is.
    func testProj11_ShellsOnlyBackgroundIsAnnouncedAtTheTurnEnd() {
        var policy = SessionAgentNoticePolicy()
        let shells = SessionSwitcherPresentation.State.live(.background, backgroundShells: 1)
        _ = policy.update(statusMap(agentStatus(1, .live(.working), at: "t0")), canPost: true)
        XCTAssertEqual(postedNotices(policy.update(statusMap(agentStatus(1, shells, at: "t1")), canPost: true))
            .map(\.title), ["Release work is idle"], "the turn ended with a shell running: notified now")
        XCTAssertEqual(policy.update(statusMap(agentStatus(1, shells, at: "t1")), canPost: true), [],
                       "a repeat poll is silent")
        XCTAssertEqual(policy.update(statusMap(agentStatus(1, .live(.stopped), at: "t1")), canPost: true), [],
                       "the shell ended at the same stamp: no second notice")
        XCTAssertEqual(policy.update(statusMap(agentStatus(1, .live(.working), at: "t2")), canPost: true),
                       [.withdraw(identifier: "workbench-session-1")], "the shell's exit woke the agent")
        XCTAssertEqual(postedNotices(policy.update(statusMap(agentStatus(1, shells, at: "t3")), canPost: true))
            .count, 1, "the next turn end: one more")
    }

    /// Ask #1217: background agents keep holding the notice back, shells
    /// beside them or not; once only shells are left it posts, once.
    func testProj11_AgentsBesideShellsStillHoldTheNoticeBack() {
        var policy = SessionAgentNoticePolicy()
        let both = SessionSwitcherPresentation.State.live(.background, backgroundAgents: 1, backgroundShells: 1)
        XCTAssertEqual(policy.update(statusMap(agentStatus(1, both, at: "t1")), canPost: true), [],
                       "an agent runs: no notice")
        let shells = SessionSwitcherPresentation.State.live(.background, backgroundShells: 1)
        XCTAssertEqual(postedNotices(policy.update(statusMap(agentStatus(1, shells, at: "t1")), canPost: true))
            .map(\.title), ["Release work is idle"], "the agent ended, the shell runs: notified")
        XCTAssertEqual(policy.update(statusMap(agentStatus(1, .live(.stopped), at: "t1")), canPost: true), [])
    }

    /// Ask #1217: a shells-only background rests as it would without the
    /// shells — open asks post no state notice (the ask did), a finish
    /// posts "finished" — and a blocked post is consumed, not replayed.
    func testProj11_ShellsOnlyBackgroundReadsItsRestingKind() {
        var asks = SessionAgentNoticePolicy()
        let withAsk = SessionSwitcherPresentation.State.live(.background, openAsks: 1, backgroundShells: 1)
        XCTAssertEqual(asks.update(statusMap(agentStatus(1, withAsk, at: "t1")), canPost: true), [])
        let withCheck = SessionSwitcherPresentation.State.live(.background, openAsks: 1, backgroundShells: 1,
                                                               openQuestionAsks: 0)
        var checks = SessionAgentNoticePolicy()
        XCTAssertEqual(checks.update(statusMap(agentStatus(4, withCheck, at: "t1", finishedAt: "t1")),
                                     canPost: true), [], "ready to check outranks finished: the check announced")

        var questionDone = SessionAgentNoticePolicy()
        XCTAssertEqual(postedNotices(questionDone.update(statusMap(agentStatus(5, withAsk, at: "t1", finishedAt: "t1")),
                                                         canPost: true)).map(\.body),
                       ["1 ask waiting for you"], "finished outranks a question ask: finished, with its asks")

        var finished = SessionAgentNoticePolicy()
        let shells = SessionSwitcherPresentation.State.live(.background, backgroundShells: 2)
        let done = agentStatus(2, shells, at: "t1", summary: "Shipped the fix", finishedAt: "t1")
        XCTAssertEqual(postedNotices(finished.update(statusMap(done), canPost: true)).map(\.title),
                       ["Release work finished"])
        XCTAssertEqual(finished.update(statusMap(agentStatus(2, .live(.finished), at: "t1", finishedAt: "t1")),
                                       canPost: true), [], "the shells ended: the same transition")

        var blocked = SessionAgentNoticePolicy()
        XCTAssertEqual(blocked.update(statusMap(agentStatus(3, shells, at: "t1")), canPost: false), [])
        XCTAssertEqual(blocked.update(statusMap(agentStatus(3, .live(.stopped), at: "t1")), canPost: true), [],
                       "seen while posting was blocked: never replayed")
    }
}
