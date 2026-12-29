import Foundation
import XCTest
@testable import WatchtowerCore
import WatchtowerTestSupport

/// The Start line's hosts, the run's browser, and every way back to words
/// (own browser spec): refused, timed out, given up, closed by the owner,
/// not mounted by the server, and the run's own ends.
extension ConnectAssistantSessionTests {
    private typealias Session = ConnectAssistantSession

    // MARK: - Fixtures

    /// A browser run whose first turn is under way, and its number.
    private func browserRun() async throws -> (session: ConnectAssistantSession, turn: Int, run: Int64) {
        let session = make(browserHarness)
        let turn = await startRun(session)
        let run = try XCTUnwrap(browsers.registered.last)
        XCTAssertEqual(session.browser, .live(run: run))
        return (session, turn, run)
    }

    private struct NotMet: Error {}

    /// Waits for plain state without real time; the test stops here, failed, when it never holds.
    private func met(_ what: String, line: UInt = #line, _ condition: @MainActor () -> Bool) async throws {
        guard await metWithinTurns(1_000_000, condition) else {
            XCTFail("never: \(what)", line: line)
            throw NotMet()
        }
    }

    /// Lets everything that could still run do so.
    private func settle() async {
        _ = await metWithinTurns(2000) { false }
    }

    /// Ends the turn at `turn` as an answer; what follows it goes out.
    private func endTurn(_ turn: Int) {
        // A turn that ends with no text counts as failed and holds its follow-ups.
        ai.emit(.text("Next step."), call: turn)
        ai.finish(call: turn)
    }

    /// Ends `turn` and checks that the hidden turn after it goes on in words, with no browser.
    private func expectWordsFollowUp(after turn: Int, line: UInt = #line) async throws {
        endTurn(turn)
        try await met("the follow-up turn", line: line) { self.ai.calls.count >= turn + 2 }
        let followUp = ai.calls[turn + 1]
        XCTAssertTrue(followUp.prompt.contains(Session.wordsFollowUp), line: line)
        XCTAssertEqual(followUp.connectArgs?.last, "words", line: line)
        XCTAssertNil(followUp.extraEnvironment[ConnectWire.browserEnv], line: line)
    }

    private func giveUp(_ host: String) -> ConnectWireRequest {
        request("browser_give_up", #"{"host":"\#(host)","reason":"This browser may not be secure"}"#)
    }

    // MARK: - The Start line

    func testStartLineHostsComeFromTheCLI() async throws {
        browsers.holdHosts()
        let session = make(browserHarness)
        XCTAssertEqual(session.startInfo, .loading)
        XCTAssertEqual(browsers.hostsAsked, 0, "nothing is asked before the panel opens")
        session.opened()
        session.opened()  // a second panel of the same session
        try await met("the hosts call") { self.browsers.isHoldingHosts }
        XCTAssertEqual(session.startInfo, .loading)
        browsers.releaseHosts(.success(ConnectStartInfo(hosts: ["api.slack.com"], chrome: false)))
        await session.hostsAnswered()
        XCTAssertEqual(session.startInfo, .ready(hosts: ["api.slack.com"], chrome: false))
        XCTAssertEqual(browsers.events, [.hosts("slack")], "asked once, and nothing else ran")
    }

    /// The Mac may have changed since the last panel: Start acts on this one's answer.
    func testEachOpenAsksAgain() async throws {
        browsers.answerHosts(.success(ConnectStartInfo(hosts: ["api.slack.com"], chrome: false)))
        let session = make(browserHarness)
        session.opened()
        await session.hostsAnswered()
        XCTAssertEqual(session.startInfo, .ready(hosts: ["api.slack.com"], chrome: false))

        browsers.holdHosts()
        session.opened()
        XCTAssertFalse(session.canStart, "the old line is no consent any more")
        session.start()
        XCTAssertEqual(session.state, .empty)
        try await met("the second hosts call") { self.browsers.isHoldingHosts }
        browsers.releaseHosts(.success(ConnectStartInfo(hosts: ["api.slack.com"], chrome: true)))
        await session.hostsAnswered()
        XCTAssertEqual(session.startInfo, .ready(hosts: ["api.slack.com"], chrome: true))
        XCTAssertTrue(browsers.registered.isEmpty)

        // The panel reopened during a run asks nothing: the consent is given.
        session.start()
        await session.prepared()
        session.opened()
        await session.hostsAnswered()
        XCTAssertEqual(browsers.hostsAsked, 2)
        XCTAssertEqual(browsers.registered.count, 1)
    }

    func testStartIsDisabledUntilTheHostsAnswer() async throws {
        browsers.holdHosts()
        let session = make(browserHarness)
        XCTAssertFalse(session.canStart)
        session.opened()
        try await met("the hosts call") { self.browsers.isHoldingHosts }
        session.start()
        XCTAssertFalse(session.canStart)
        XCTAssertEqual(session.state, .empty, "no consent without the line")
        browsers.releaseHosts(.success(FakeConnectBrowserRuns.startInfo))
        await session.hostsAnswered()
        XCTAssertTrue(session.canStart)
        XCTAssertEqual(session.state, .empty, "the early press starts nothing later")
        XCTAssertTrue(browsers.registered.isEmpty)
    }

    func testWordsHarnessNeverAsksForHosts() async {
        let session = make(wordsHarness)
        XCTAssertEqual(session.startInfo, .notNeeded)
        XCTAssertTrue(session.canStart)
        let turn = await startRun(session)
        XCTAssertEqual(ai.calls[turn].connectArgs?.last, "words")
        XCTAssertTrue(browsers.events.isEmpty)
        XCTAssertNil(session.notice, "words is not a fall back here")
    }

    func testHostsCallTimesOut() async throws {
        browsers.holdHosts()
        let session = make(browserHarness)
        session.opened()
        try await met("the hosts call and its timer") { self.browsers.isHoldingHosts && self.clock.sleeperCount == 1 }
        clock.advance(by: .milliseconds(4999))
        await settle()
        XCTAssertEqual(session.startInfo, .loading)
        clock.advance(by: .milliseconds(1))
        try await met("the time-out") { session.startInfo == .failed }
        XCTAssertTrue(session.canStart)
        try await met("the process ended") { self.browsers.cancelledHosts == 1 }
        XCTAssertEqual(session.state, .empty)
    }

    func testFailedHostsAreAskedAgainOnStart() async {
        browsers.answerHosts(.failure(FakeConnectBrowserRuns.Refused()))
        let session = make(browserHarness)
        session.opened()
        await session.hostsAnswered()
        XCTAssertEqual(session.startInfo, .failed)

        session.start()
        XCTAssertEqual(session.startInfo, .loading)
        await session.hostsAnswered()
        XCTAssertEqual(session.startInfo, .ready(hosts: FakeConnectBrowserRuns.startInfo.hosts, chrome: true))
        XCTAssertEqual(session.state, .empty, "the line is shown first")
        XCTAssertTrue(browsers.registered.isEmpty)
        XCTAssertTrue(ai.calls.isEmpty)

        session.start()
        await session.prepared()
        XCTAssertEqual(browsers.registered.count, 1, "the second press consents")
    }

    func testHostsFailingTwiceStartsInWords() async {
        let failed = Result<ConnectStartInfo, any Error>.failure(FakeConnectBrowserRuns.Refused())
        browsers.answerHosts(failed, failed)
        let session = make(browserHarness)
        session.opened()
        await session.hostsAnswered()
        session.start()
        await session.hostsAnswered()
        await session.prepared()
        await session.engine?.started()
        XCTAssertEqual(session.notice, "Couldn't open the browser. I'll tell you each step instead.")
        XCTAssertEqual(session.mode, .words)
        XCTAssertEqual(session.browser, .none)
        XCTAssertEqual(ai.calls.map { $0.connectArgs?.last }, ["words"])
        XCTAssertEqual(browsers.events, [.hosts("slack"), .hosts("slack")], "no register, no grant")
    }

    /// Retry after a run whose sites were never read: the answer that comes now
    /// is a line the owner has not seen, so he presses Start for it.
    func testRetryWithSitesReadAtLastWaitsForStart() async throws {
        let failed = Result<ConnectStartInfo, any Error>.failure(FakeConnectBrowserRuns.Refused())
        browsers.answerHosts(failed, failed)
        let session = make(browserHarness)
        session.opened()
        await session.hostsAnswered()
        session.start()
        await session.hostsAnswered()
        await session.prepared()
        await session.engine?.started()
        XCTAssertEqual(ai.calls.map { $0.connectArgs?.last }, ["words"])

        session.retry()
        await session.hostsAnswered()
        await session.prepared()
        await settle()
        XCTAssertEqual(session.state, .empty)
        XCTAssertTrue(session.canStart)
        XCTAssertEqual(session.startInfo, .ready(hosts: FakeConnectBrowserRuns.startInfo.hosts, chrome: true))
        XCTAssertNil(session.notice)
        XCTAssertEqual(browsers.events, [.hosts("slack"), .hosts("slack"), .hosts("slack")], "no register, no grant")
        XCTAssertEqual(ai.calls.count, 1)

        session.start()
        await session.prepared()
        await session.engine?.started()
        let run = try XCTUnwrap(browsers.registered.first)
        XCTAssertEqual(session.browser, .live(run: run))
        XCTAssertEqual(ai.calls.last?.connectArgs?.last, "browser")
    }

    /// No sites is nothing to consent to: the same as no answer.
    func testNoHostsIsAFailedAnswer() async {
        browsers.answerHosts(.success(ConnectStartInfo(hosts: [], chrome: true)))
        let session = make(browserHarness)
        session.opened()
        await session.hostsAnswered()
        XCTAssertEqual(session.startInfo, .failed)
    }

    /// Words chosen while the second question runs: its failure starts nothing more.
    func testLateHostsFailureStartsNothing() async throws {
        browsers.answerHosts(.failure(FakeConnectBrowserRuns.Refused()))
        let session = make(browserHarness)
        session.opened()
        await session.hostsAnswered()
        browsers.holdHosts()
        session.start()
        try await met("the second hosts call") { self.browsers.isHoldingHosts }
        session.guideInWords()
        await session.prepared()
        await session.engine?.started()
        XCTAssertEqual(ai.calls.count, 1)
        session.cancel()
        browsers.releaseHosts(.failure(FakeConnectBrowserRuns.Refused()))
        await session.hostsAnswered()
        await settle()
        XCTAssertEqual(session.state, .empty)
        XCTAssertNil(session.notice)
        XCTAssertEqual(ai.calls.count, 1)
    }

    /// The panel closed while the hosts are asked: the process ends, and the next panel asks again.
    func testCloseDuringTheHostsCall() async throws {
        let session = make(browserHarness)
        browsers.holdHosts()
        session.opened()
        try await met("the hosts call") { self.browsers.isHoldingHosts }
        session.close()
        try await met("the process ended") { self.browsers.cancelledHosts == 1 }
        XCTAssertEqual(session.startInfo, .loading)
        session.opened()
        await session.hostsAnswered()
        XCTAssertEqual(browsers.hostsAsked, 2)
        XCTAssertTrue(session.canStart)
    }

    // MARK: - The run's browser

    func testStartRegistersGrantsThenRunsTheFirstTurnInBrowserMode() async throws {
        let session = make(browserHarness)
        browsers.holdGrants()
        session.opened()
        await session.hostsAnswered()
        session.start()
        session.start()  // a double press is one run
        try await met("the grant") { self.browsers.isHoldingGrant }
        let run = try XCTUnwrap(browsers.registered.first)
        XCTAssertTrue((1..<(Int64(1) << 53)).contains(run))
        XCTAssertEqual(browsers.events, [.hosts("slack"), .register(run), .grant(run)])
        XCTAssertEqual(session.state, .thinking)
        XCTAssertTrue(ai.calls.isEmpty, "no turn, and no probe, before the grant")

        browsers.releaseGrants(.success(ConnectGrantOutcome(chromeFailed: false)))
        await session.prepared()
        await session.engine?.started()
        XCTAssertEqual(ai.calls.count, 1)
        let call = ai.calls[0]
        XCTAssertEqual(call.connectArgs, ["--tools", "connect", "--connect-service", "slack", "--connect-mode", "browser"])
        XCTAssertEqual(call.extraEnvironment[ConnectWire.browserEnv], String(run))
        let token = try XCTUnwrap(call.extraEnvironment[ConnectWire.tokenEnv])
        XCTAssertEqual(browsers.token(registered: run), token, "the socket's token is the browser's")
        XCTAssertEqual(browsers.token(granted: run), token)
        XCTAssertFalse(call.prompt.contains(token) || (call.systemPrompt ?? "").contains(token))
        XCTAssertEqual(session.browser, .live(run: run))
        XCTAssertEqual(session.mode, .browser)
        XCTAssertNil(session.notice)
    }

    func testNoCallReachesTheRunWhileTheBrowserOpens() async throws {
        let session = make(browserHarness)
        browsers.holdGrants()
        session.opened()
        await session.hostsAnswered()
        session.start()
        try await met("the grant") { self.browsers.isHoldingGrant }
        let refused = await session.handle(request("connect_start"))
        XCTAssertEqual(refused.error?.code, .closed)
        XCTAssertEqual(refused.error?.message, Session.openingMessage)
        XCTAssertTrue(driver.starts.isEmpty)
    }

    func testBrowserThatCannotStartFallsBackToWords() async throws {
        browsers.answerGrants(.failure(FakeConnectBrowserRuns.Refused()))
        let refused = make(browserHarness)
        let turn = await startRun(refused)
        let run = try XCTUnwrap(browsers.registered.first)
        XCTAssertEqual(browsers.events.suffix(3), [.register(run), .grant(run), .end(run)])
        XCTAssertEqual(refused.notice, "Couldn't open the browser. I'll tell you each step instead.")
        XCTAssertEqual(refused.browser, .none)
        XCTAssertEqual(ai.calls[turn].connectArgs?.last, "words")
        XCTAssertEqual(ai.calls[turn].prompt, Session.startPrompt, "words from the first turn: no follow-up")
        XCTAssertNil(ai.calls[turn].extraEnvironment[ConnectWire.browserEnv])

        // The grant hangs, and its process does not even end when told to.
        browsers.holdGrants(endsOnCancel: false)
        let hung = make(browserHarness)
        hung.opened()
        await hung.hostsAnswered()
        await settle()
        hung.start()
        try await met("the grant and its timer") { self.browsers.isHoldingGrant && self.clock.sleeperCount == 1 }
        clock.advance(by: .seconds(119))
        await settle()
        XCTAssertNil(hung.notice)
        XCTAssertEqual(ai.calls.count, turn + 1)
        clock.advance(by: .seconds(1))
        try await met("the time-out") { hung.notice == Session.noBrowserNotice }
        await hung.prepared()
        await hung.engine?.started()
        let second = try XCTUnwrap(browsers.registered.last)
        XCTAssertEqual(browsers.events.last, .end(second))
        XCTAssertEqual(ai.calls.last?.connectArgs?.last, "words")
        try await met("the process was told to end") { self.browsers.cancelledGrants == 1 }

        // Its late success brings no browser back.
        browsers.releaseGrants(.success(ConnectGrantOutcome(chromeFailed: true)))
        await settle()
        XCTAssertEqual(hung.browser, .none)
        XCTAssertEqual(hung.notice, Session.noBrowserNotice)
    }

    func testChromeFailureShowsOneLine() async {
        browsers.answerGrants(.success(ConnectGrantOutcome(chromeFailed: true)))
        let session = make(browserHarness)
        let turn = await startRun(session)
        XCTAssertEqual(session.notice, "Couldn't use your Chrome logins: sign in here when a site asks.")
        XCTAssertEqual(session.mode, .browser, "the browser still works")
        XCTAssertEqual(ai.calls[turn].connectArgs?.last, "browser")

        session.retry()
        XCTAssertNil(session.notice)
        await session.prepared()
        XCTAssertNil(session.notice, "a run whose logins were taken says nothing")
    }

    func testGiveUpSwitchesToWords() async throws {
        let (session, turn, run) = try await browserRun()
        let answer = await session.handle(giveUp("App.Slack.com."))
        XCTAssertNil(answer.error)
        XCTAssertEqual(session.browser, .refused(run: run, site: "app.slack.com"))
        XCTAssertEqual(session.mode, .words)
        XCTAssertEqual(session.notice, "app.slack.com didn't let Watchtower's browser sign in. "
            + "I'll tell you each step instead: do them in your own browser.")
        XCTAssertEqual(browsers.events.last, .retire(run), "retired, not ended")

        // Said twice, it counts once.
        _ = await session.handle(giveUp("api.slack.com"))
        _ = await session.handle(request("browser_unavailable"))
        XCTAssertEqual(session.browser, .refused(run: run, site: "app.slack.com"))
        XCTAssertEqual(browsers.events.last, .retire(run))
        try await expectWordsFollowUp(after: turn)
        endTurn(turn + 1)
        try await met("the run waits") { session.state == .listening }
        await settle()
        XCTAssertEqual(ai.calls.count, turn + 2, "one follow-up")
    }

    /// A host the grant does not cover is the model's word: the line does not repeat it.
    func testGiveUpNamesOnlyAGrantedSite() async throws {
        for host in ["evil.example.com", "api.slack.com.example.com", "xapi.slack.com", "call me now.api.slack.com", "slack.com"] {
            let (session, _, run) = try await browserRun()
            _ = await session.handle(giveUp(host))
            XCTAssertEqual(session.browser, .refused(run: run, site: nil), host)
            XCTAssertEqual(session.notice, "A site didn't let Watchtower's browser sign in. "
                + "I'll tell you each step instead: do them in your own browser.")
            session.close()
        }
        let (session, _, run) = try await browserRun()
        _ = await session.handle(giveUp("login.api.slack.com"))
        XCTAssertEqual(session.browser, .refused(run: run, site: "login.api.slack.com"), "a grant covers subdomains")
    }

    func testRefusedBrowserStaysUntilTheOwnerClosesIt() async throws {
        let (session, turn, run) = try await browserRun()
        _ = await session.handle(giveUp("app.slack.com"))
        try await expectWordsFollowUp(after: turn)
        XCTAssertEqual(session.browser, .refused(run: run, site: "app.slack.com"), "the owner may still use it")
        let notice = session.notice

        browsers.close(run: run)
        XCTAssertEqual(session.browser, .none)
        XCTAssertEqual(session.notice, notice, "the reason stands; no second line")
        endTurn(turn + 1)
        try await met("the run waits") { session.state == .listening }
        await settle()
        XCTAssertEqual(ai.calls.count, turn + 2, "and no second follow-up")
        session.cancel()
        XCTAssertFalse(browsers.events.contains(.end(run)), "it is gone already")
    }

    func testBrowserEndedMidRunSwitchesToWords() async throws {
        let (session, turn, run) = try await browserRun()
        browsers.close(run: run)
        XCTAssertEqual(session.browser, .none)
        XCTAssertEqual(session.mode, .words)
        XCTAssertEqual(session.notice, "The browser stopped. I'll tell you each step instead.")
        XCTAssertEqual(session.state, .thinking, "not an error")
        browsers.close(run: run)
        try await expectWordsFollowUp(after: turn)
        endTurn(turn + 1)
        try await met("the run waits") { session.state == .listening }
        await settle()
        XCTAssertEqual(ai.calls.count, turn + 2, "once")
    }

    /// The browser closed while Start still opens it: words from the first turn.
    func testBrowserEndedDuringTheGrant() async throws {
        browsers.holdGrants()
        let session = make(browserHarness)
        session.opened()
        await session.hostsAnswered()
        session.start()
        try await met("the grant") { self.browsers.isHoldingGrant }
        browsers.close(run: try XCTUnwrap(browsers.registered.first))
        browsers.releaseGrants(.success(ConnectGrantOutcome(chromeFailed: true)))
        await session.prepared()
        await session.engine?.started()
        XCTAssertEqual(session.browser, .none)
        XCTAssertEqual(session.notice, Session.stoppedNotice)
        XCTAssertEqual(ai.calls.map { $0.connectArgs?.last }, ["words"])
        XCTAssertEqual(ai.calls[0].prompt, Session.startPrompt)
    }

    /// The browser closed after the run failed: nothing starts behind the error.
    func testBrowserEndedAfterAFailureSendsNothing() async throws {
        let (session, turn, run) = try await browserRun()
        ai.finish(call: turn, throwing: WatchtowerAIError.cliNotFound)
        await untilObserved { session.state == .failed(.harnessMissing) }
        browsers.close(run: run)
        XCTAssertEqual(session.browser, .none)
        await settle()
        XCTAssertEqual(session.state, .failed(.harnessMissing))
        XCTAssertEqual(ai.calls.count, turn + 1)
    }

    func testBrowserUnavailableFromTheServerFallsBackToWords() async throws {
        let (session, turn, run) = try await browserRun()
        let answer = await session.handle(request("browser_unavailable"))
        XCTAssertNil(answer.error)
        XCTAssertEqual(browsers.events.last, .end(run))
        XCTAssertEqual(session.browser, .none)
        XCTAssertEqual(session.notice, "Couldn't open the browser. I'll tell you each step instead.")
        let events = browsers.events
        _ = await session.handle(request("browser_unavailable"))
        _ = await session.handle(giveUp("app.slack.com"))
        XCTAssertEqual(browsers.events, events, "once per run")
        XCTAssertEqual(session.browser, .none)
        try await expectWordsFollowUp(after: turn)
        endTurn(turn + 1)
        try await met("the run waits") { session.state == .listening }
        await settle()
        XCTAssertEqual(ai.calls.count, turn + 2)
    }

    func testDoneEndsTheBrowser() async throws {
        let (session, turn, run) = try await browserRun()
        driver.waitAnswers = [.connected(account: "acme")]
        _ = await session.handle(request("connect_start"))
        _ = await session.handle(request("connect_wait"))
        try await met("the browser ended") { self.browsers.events.last == .end(run) }
        XCTAssertEqual(session.browser, .none)
        XCTAssertNil(session.notice, "nothing went wrong")
        XCTAssertEqual(session.engine?.spec.toolAccess, .connect(service: "slack", mode: .words))
        endTurn(turn)
        await settle()
        XCTAssertEqual(ai.calls.count, turn + 1, "no follow-up")
    }

    func testDoneAfterAGiveUpEndsTheBrowserToo() async throws {
        let (session, _, run) = try await browserRun()
        _ = await session.handle(giveUp("app.slack.com"))
        driver.waitAnswers = [.connected(account: "acme")]
        _ = await session.handle(request("connect_start"))
        _ = await session.handle(request("connect_wait"))
        try await met("the browser ended") { self.browsers.events.last == .end(run) }
        XCTAssertEqual(session.browser, .none)
        XCTAssertNil(session.notice, "connected: no step is left to tell")
    }

    func testHarnessSwitchEndsTheConnectGrant() async throws {
        let (session, _, run) = try await browserRun()
        session.switchHarness(wordsHarness)
        XCTAssertEqual(browsers.events.last, .end(run))
        XCTAssertEqual(session.browser, .none)
        XCTAssertEqual(session.startInfo, .notNeeded)
        XCTAssertTrue(session.canStart)
        XCTAssertEqual(session.mode, .words)

        // Back: the line is asked for again.
        session.switchHarness(browserHarness)
        XCTAssertEqual(session.startInfo, .loading)
        await session.hostsAnswered()
        XCTAssertTrue(session.canStart)
        XCTAssertEqual(session.mode, .browser)
    }

    func testCancelAndCloseEndTheBrowser() async throws {
        let (cancelled, _, first) = try await browserRun()
        cancelled.cancel()
        XCTAssertEqual(browsers.events.last, .end(first))
        XCTAssertEqual(cancelled.browser, .none)

        let (closed, _, second) = try await browserRun()
        closed.close()
        closed.close()
        XCTAssertEqual(browsers.events.last, .end(second))
        XCTAssertEqual(browsers.events.filter { $0 == .end(second) }.count, 1)

        // After a give-up the owner's browser goes with the run too.
        let (refused, _, third) = try await browserRun()
        _ = await refused.handle(giveUp("app.slack.com"))
        refused.cancel()
        XCTAssertEqual(browsers.events.last, .end(third))
        XCTAssertNil(refused.notice)
        browsers.close(run: third)
        XCTAssertNil(refused.notice, "a late end of an old run says nothing")
    }

    /// App quit during a run, and while Start still opens the browser: both
    /// browsers end, and the grant's process ends.
    func testAppQuitEndsTheBrowser() async throws {
        let (session, turn, run) = try await browserRun()
        let center = ConnectAssistantCenter { _ in session }
        _ = center.session(for: "slack")
        center.closeAll()
        XCTAssertEqual(browsers.events.last, .end(run))

        browsers.holdGrants()
        session.start()
        try await met("the grant") { self.browsers.isHoldingGrant }
        session.close()
        XCTAssertEqual(browsers.events.last, .end(try XCTUnwrap(browsers.registered.last)))
        try await met("the process ended") { self.browsers.cancelledGrants == 1 }
        await settle()
        XCTAssertEqual(session.state, .empty)
        XCTAssertEqual(ai.calls.count, turn + 1)
    }

    func testRetryIsANewRunWithANewNumberAndBrowser() async throws {
        let (session, turn, first) = try await browserRun()
        browsers.close(run: first)
        XCTAssertEqual(session.mode, .words)
        session.retry()
        await session.prepared()
        await session.engine?.started()
        let second = try XCTUnwrap(browsers.registered.last)
        XCTAssertNotEqual(second, first)
        XCTAssertEqual(session.browser, .live(run: second))
        XCTAssertNil(session.notice)
        XCTAssertEqual(ai.calls[turn + 1].connectArgs?.last, "browser", "each run tries the browser again")
        XCTAssertEqual(ai.calls[turn + 1].extraEnvironment[ConnectWire.browserEnv], String(second))
        XCTAssertNotEqual(browsers.token(registered: second), browsers.token(registered: first))
        browsers.close(run: first)
        XCTAssertEqual(session.browser, .live(run: second), "the old run's end is not this run's")
    }

    func testRetryDuringGrantEndsTheOldRun() async throws {
        browsers.holdGrants(endsOnCancel: false)
        let session = make(browserHarness)
        session.opened()
        await session.hostsAnswered()
        session.start()
        try await met("the grant") { self.browsers.isHoldingGrant }
        let first = try XCTUnwrap(browsers.registered.first)
        browsers.passNewGrants()

        session.retry()
        await session.prepared()
        await session.engine?.started()
        let second = try XCTUnwrap(browsers.registered.last)
        XCTAssertEqual(browsers.events, [.hosts("slack"), .register(first), .grant(first), .end(first),
                                         .register(second), .grant(second)])
        XCTAssertEqual(session.browser, .live(run: second))

        browsers.releaseGrants(.success(ConnectGrantOutcome(chromeFailed: true)))
        await settle()
        XCTAssertNil(session.notice, "the old grant's late result is ignored")
        XCTAssertEqual(session.browser, .live(run: second))
        XCTAssertEqual(ai.calls.count, 1)
    }

    func testNoSwitchBackToTheBrowserInTheSameRun() async throws {
        let (session, turn, run) = try await browserRun()
        browsers.close(run: run)
        try await expectWordsFollowUp(after: turn)
        endTurn(turn + 1)
        try await met("the run waits") { session.state == .listening }
        session.engine?.send("Can you use the browser again?")
        try await met("the owner's turn") { self.ai.calls.count == turn + 3 }
        XCTAssertEqual(ai.calls[turn + 2].connectArgs?.last, "words")
        XCTAssertEqual(session.mode, .words)
        XCTAssertEqual(browsers.registered, [run])
    }

    func testOllamaAndWordsHarnessNeverRegisterABrowser() async throws {
        let ollama = ConnectHarness(id: "ollama", name: "Ollama", capability: .words)
        for harness in [wordsHarness, ollama] {
            let session = ConnectAssistantSession(
                service: "slack", displayName: "Slack", harnesses: [harness], initial: harness, driver: driver,
                aiService: ai, browsers: browsers, gate: EmbeddedStreamGate(), clock: clock)
            let turn = await startRun(session)
            XCTAssertEqual(ai.calls[turn].connectArgs?.last, "words")
            session.close()
        }
        // "Guide me in words" on a browser harness, even before the hosts answered.
        browsers.holdHosts()
        let chosen = make(browserHarness)
        chosen.opened()
        chosen.guideInWords()
        await chosen.prepared()
        await chosen.engine?.started()
        XCTAssertEqual(ai.calls.last?.connectArgs?.last, "words")
        XCTAssertNil(chosen.notice)
        XCTAssertTrue(browsers.registered.isEmpty)
    }

    // MARK: - The secret card and the browser

    /// Opens a secret card on `session` and returns the held call.
    private func openCard(_ session: ConnectAssistantSession) async throws -> Task<ConnectWireResponse, Never> {
        let call = request("request_secret", #"{"kind":"slack_config_token","label":"Token"}"#)
        let held = Task { await session.handle(call) }
        try await met("the card") { session.state == .secret(label: "Token") }
        return held
    }

    func testSecretCardSealsTheRunsBrowser() async throws {
        let (session, _, run) = try await browserRun()
        let first = try await openCard(session)
        XCTAssertEqual(browsers.events.last, .seal(run))
        session.controller?.cancelSecret()
        XCTAssertEqual(browsers.events.last, .unseal(run))
        _ = await first.value

        // Closed under the card: nothing left to unseal, and the step goes on.
        let second = try await openCard(session)
        browsers.close(run: run)
        session.controller?.cancelSecret()
        let answer = await second.value
        XCTAssertNil(answer.error)
        XCTAssertEqual(browsers.events.last, .seal(run))
    }

    /// A browser that was given up has no agent to hide a secret from: no card
    /// seals it. One sealed before that is still opened again for the owner.
    func testGivenUpBrowserIsNotSealed() async throws {
        let (session, _, run) = try await browserRun()
        let first = try await openCard(session)
        _ = await session.handle(giveUp("app.slack.com"))
        XCTAssertEqual(browsers.events.suffix(2), [.seal(run), .retire(run)])
        session.controller?.cancelSecret()
        _ = await first.value
        XCTAssertEqual(browsers.events.last, .unseal(run))

        let events = browsers.events
        let second = try await openCard(session)
        session.controller?.cancelSecret()
        _ = await second.value
        XCTAssertEqual(browsers.events, events)
    }

    /// The host may end the browser inside our own unseal, before that call
    /// returned: the step is still answered, and the run goes on in words once.
    func testBrowserThatEndsInsideOurOwnUnseal() async throws {
        let (session, turn, run) = try await browserRun()
        browsers.during = { [browsers] event in if event == .unseal(run) { browsers.close(run: run) } }
        let held = try await openCard(session)
        session.controller?.cancelSecret()
        let answer = await held.value
        XCTAssertNil(answer.error)
        XCTAssertEqual(session.browser, .none)
        XCTAssertEqual(session.notice, Session.stoppedNotice)
        try await expectWordsFollowUp(after: turn)
    }

    /// The same inside our own give-back: the give-up's line stands.
    func testBrowserThatEndsInsideOurOwnRetire() async throws {
        let (session, turn, run) = try await browserRun()
        browsers.during = { [browsers] event in if event == .retire(run) { browsers.close(run: run) } }
        _ = await session.handle(giveUp("app.slack.com"))
        XCTAssertEqual(session.browser, .none)
        XCTAssertEqual(session.notice, Session.refusedNotice(site: "app.slack.com"))
        try await expectWordsFollowUp(after: turn)
    }
}
