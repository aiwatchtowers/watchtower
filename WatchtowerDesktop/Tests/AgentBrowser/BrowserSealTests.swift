import Observation
import WatchtowerTestSupport
import WebKit
import XCTest
@testable import WatchtowerDesktop

/// The owner's own step in the browser of a connect run: what the page shows meanwhile
/// never reaches the agent.
@MainActor
final class BrowserSealTests: XCTestCase {
    private let clock = TowerTestClock()
    private var made: [BoundaryFixture] = []
    private var spare: (space: BrowserWorkspace, host: BrowserHost)?
    /// What `sealTestEndPage` does before it ends a page.
    fileprivate static var onEndPage: () -> Void = {}

    private static let key = BrowserKey.connect(7)
    private static let secret = "<p id='secret'>client-secret-value</p><button>Copy</button>"

    override func tearDown() async throws {
        made.forEach { $0.end() }
        spare?.host.stop()
        (made, spare) = ([], nil)
        Self.onEndPage = {}
    }

    private func fixture(endPage: Selector? = nil) async throws -> BoundaryFixture {
        let page = try await BoundaryFixture(connect: 7, wheelClock: clock, endPage: endPage)
        made.append(page)
        page.host.commands.signinAddress = { URL(string: "http://\($0)/") }
        page.proxy.serve(BoundaryFixture.allowed + "/", .html("Sign in"))
        try await page.open(html: Self.secret)
        return page
    }

    /// A host whose boundary and commands are the test's.
    private func bare(_ change: (inout BrowserHost.Parts) -> Void) async throws -> (host: BrowserHost, client: BrowserTestClient) {
        let space = try BrowserWorkspace()
        let host = space.host(change)
        spare = (space, host)
        try host.start()
        await host.started()
        let client = try await space.connectClient(7, on: host)
        _ = try await client.ensure()
        return (host, client)
    }

    private func openSignin(_ page: BoundaryFixture, line: UInt = #line) async throws {
        let answer = try await page.command("login_open", ["host": BoundaryFixture.allowed, "ref": "connect:7"])
        XCTAssertNil(answer.error, answer.line, line: line)
    }

    private func assertSealed(_ answer: CommandAnswer, _ what: String = "", line: UInt = #line) {
        XCTAssertEqual(answer.error?.code, .ownerWheel, what, line: line)
        XCTAssertEqual(answer.error?.message, "the owner is doing a step only they can do", what, line: line)
        XCTAssertNil(answer.response.result, what, line: line)
    }

    private func assertHeld(_ page: BoundaryFixture, _ what: String, line: UInt = #line) {
        XCTAssertTrue(page.instance.isSealed, what, line: line)
        XCTAssertEqual(page.instance.wheel.holder, .owner, what, line: line)
        XCTAssertFalse(page.instance.wheel.isFree, what, line: line)
    }

    // MARK: - Sealed

    func testSealedBrowserAnswersNoCommand() async throws {
        let page = try await fixture()
        _ = try await page.read()
        page.host.sealConnectRun(7)
        assertHeld(page, "at once")
        let commands: [(String, [String: Any])] = [
            ("open", ["url": "http://allowed.example.com/page"]), ("read", ["mode": "text"]), ("read", ["mode": "outline"]),
            ("act", ["ref": "o1", "action": "click"]), ("eval", ["js": "return 1"]), ("screenshot", [:]), ("cookies", ["host": "allowed.example.com"]),
            ("login_open", ["host": "allowed.example.com", "ref": "connect:7"]), ("login_state", [:]), ("status", [:]), ("ensure", [:])
        ]
        for (cmd, args) in commands { assertSealed(try await page.command(cmd, args), cmd) }
        // The page is the owner's and stays as it was.
        let shown = try await page.text("document.getElementById('secret').textContent")
        XCTAssertEqual(shown, "client-secret-value")

        page.host.unsealConnectRun(7)
        let reply = try await page.open(html: "Next")
        XCTAssertNil(reply.error, "it works on after the step")
    }

    func testResultOfARunningCommandIsDropped() async throws {
        let page = try await fixture()
        let script = await page.waitingScript()
        page.host.sealConnectRun(7)
        assertSealed(try await script.value)
        // Not the next command's answer either.
        try await page.endScript()
        assertSealed(try await page.command("read", ["mode": "text"], id: 2))
    }

    /// The command ends only when the step is over: its result was read in the step.
    func testResultThatComesAfterTheStepIsDropped() async throws {
        let gate = BrowserGate()
        let made = try await bare {
            $0.handler = FakeHandler { request, _ in
                await gate.pass()
                return .success(request.id, .string("client-secret-value"))
            }
        }
        async let answer = made.client.call("read")
        await eventually("the command runs") { gate.arrived == 1 }
        made.host.sealConnectRun(7)
        made.host.unsealConnectRun(7)
        XCTAssertEqual(made.host.instance(for: Self.key)?.isSealed, false)
        gate.open()
        assertSealed(CommandAnswer(response: try await answer))
        let next = try await made.client.call("read", id: 2)
        XCTAssertNil(next.error)
    }

    /// An act that stood at the wheel was meant for the page before.
    func testWaitingActIsNotDoneAfterTheStep() async throws {
        let page = try await fixture()
        _ = try await page.read()
        page.instance.wheel.takeOver()
        let act = Task { try await page.act("o1") }
        await eventually("the act waits") { page.instance.wheel.waitingCount == 1 }
        page.host.sealConnectRun(7)
        page.host.unsealConnectRun(7)
        assertSealed(try await act.value)
        XCTAssertEqual(page.instance.wheel.waitingCount, 0)
    }

    func testSealHoldsTheWheelThroughASignin() async throws {
        let page = try await fixture()
        try await openSignin(page)
        page.host.sealConnectRun(7)
        page.instance.endSignin(.done)
        XCTAssertEqual(page.instance.signin?.state, .done)
        assertHeld(page, "Done")
        page.instance.signin = BrowserSignin(host: BoundaryFixture.allowed, ref: "connect:7")
        page.instance.endSignin(.cancelled)
        XCTAssertEqual(page.instance.signin?.state, .cancelled)
        assertHeld(page, "Cancel")
        page.instance.wheel.giveBack()
        assertHeld(page, "Give back")
        page.instance.wheel.ownerInput(at: page.space.now)
        await eventually("no time runs") { clock.sleeperCount == 0 }
        clock.advance(by: .seconds(5000))
        assertHeld(page, "the timer")
        assertSealed(CommandAnswer(response: try await page.install([BoundaryFixture.other])), "a grant")
        XCTAssertEqual(page.instance.grant?.domains, [BoundaryFixture.allowed])
        assertHeld(page, "a grant")
        page.host.sealConnectRun(7)
        assertHeld(page, "a second seal")
    }

    /// The 900 s of a sign-in end it, not the seal.
    func testSigninTimeUnderTheSealKeepsTheWheel() async throws {
        let page = try await fixture()
        try await openSignin(page)
        page.host.sealConnectRun(7)
        await clock.waitForSleepers(1)
        clock.advance(by: .seconds(900))
        await eventually("the sign-in is cancelled") { page.instance.signin?.state == .cancelled }
        assertHeld(page, "the sign-in's time")
    }

    /// The seal falls while a grant is being put in force: it is not, nor later.
    func testSealStopsAGrantInstall() async throws {
        let boundary = FakeBoundary(), gate = BrowserGate()
        boundary.gate = gate
        let made = try await bare { $0.makeBoundary = { _ in boundary } }
        let space = try XCTUnwrap(spare?.space), instance = try XCTUnwrap(made.host.instance(for: Self.key))
        let grant = try space.grant(Self.key, instance: instance.id.uuidString, granted: [BoundaryFixture.allowed]).id
        async let answer = made.client.call("install_grant", args: #"{"grant_id":\#(grant),"cookies":[]}"#)
        await eventually("the install reached the boundary") { gate.arrived == 1 }
        made.host.sealConnectRun(7)
        assertSealed(CommandAnswer(response: try await answer))
        gate.open()
        await eventually("its folder is gone") { !FileManager.default.fileExists(atPath: space.folders.path(grant)) }
        XCTAssertNil(instance.grant)
        XCTAssertEqual(instance.wheel.holder, .owner)
    }

    // MARK: - The end of the step

    func testUnsealClosesThePageFirst() async throws {
        let page = try await fixture(endPage: #selector(WKWebView.sealTestEndPage))
        let jar = page.view.configuration.websiteDataStore.httpCookieStore
        let cookie = try XCTUnwrap(HTTPCookie(properties: [
            .name: "sid", .value: "1", .domain: BoundaryFixture.allowed, .path: "/", .expires: Date.now.addingTimeInterval(3600)
        ]))
        await jar.setCookie(cookie)
        page.host.sealConnectRun(7)
        let instance = page.instance, wheel = instance.wheel, boundary = try page.boundary
        var events: [String] = []
        Self.onEndPage = {
            XCTAssertTrue(wheel.isSealed)
            XCTAssertEqual(wheel.holder, .owner)
            XCTAssertFalse(boundary.isAfterOwnersStep, "the text comes after the page")
            events.append("page ended")
        }
        withObservationTracking { _ = wheel.isSealed } onChange: {
            MainActor.assumeIsolated {
                XCTAssertTrue(boundary.isAfterOwnersStep, "the text is there before the flag goes")
                XCTAssertEqual(wheel.holder, .owner)
                events.append("flag cleared")
            }
        }
        let returned = wheel.onReturn
        wheel.onReturn = {
            XCTAssertFalse(wheel.isSealed)
            events.append("wheel returned")
            returned()
        }
        page.host.unsealConnectRun(7)
        XCTAssertEqual(events, ["page ended", "flag cleared", "wheel returned"], "all of it before unseal returns")
        XCTAssertEqual(wheel.holder, .agent)

        await eventually("the text is shown") { !page.view.isLoading && page.view.url?.absoluteString == "about:blank" }
        let said = try await page.text("document.getElementById('closed').textContent.trim()")
        XCTAssertEqual(said, "This page was closed after your step.")
        let styled = try await page.text("String(document.querySelector('style') !== null)")
        XCTAssertEqual(styled, "true", "the page of the app's resources, not the bare text in its place")
        XCTAssertEqual(BrowserPanelModel(key: Self.key, host: page.host).state, .closedAfterStep)
        XCTAssertEqual(instance.crashes, 0, "the end of the page is no crash")
        let kept = await jar.allCookies().map(\.name)
        XCTAssertEqual(kept, ["sid"])
        // Nothing of the page is left to read, and no way back to it.
        let read = try await page.command("read", ["mode": "text"])
        XCTAssertFalse(read.line.contains("client-secret-value"), read.line)
        let next = try await page.open(html: "Next", at: "/next")
        XCTAssertNil(next.error)
        XCTAssertFalse(boundary.isAfterOwnersStep)
    }

    func testSealWithoutABrowserDoesNothing() async throws {
        let space = try BrowserWorkspace()
        let host = space.host()
        spare = (space, host)
        try host.start()
        await host.started()
        host.registerConnectRun(7, token: BrowserWorkspace.token(7))
        for run in [Int64(7), 8] {
            host.unsealConnectRun(run)
            host.sealConnectRun(run)
            XCTAssertFalse(host.connectRunHasBrowser(run))
        }
        // A browser that comes later is not sealed.
        let client = try await space.connectClient(7)
        _ = try await client.ensure()
        let instance = try XCTUnwrap(host.instance(for: Self.key))
        XCTAssertFalse(instance.isSealed)
        // An unseal without a seal takes nothing away.
        host.unsealConnectRun(7)
        XCTAssertNil(instance.closed)
        XCTAssertEqual(instance.wheel.holder, .agent)
    }

    func testUnsealCancelsAnOpenSignin() async throws {
        let page = try await fixture()
        try await openSignin(page)
        page.host.sealConnectRun(7)
        page.host.unsealConnectRun(7)
        XCTAssertEqual(page.instance.signin?.state, .cancelled)
        XCTAssertEqual(page.instance.wheel.holder, .agent)
        let state = try await page.command("login_state")
        XCTAssertEqual(state.text("state"), "cancelled", state.line)
        XCTAssertEqual(try page.space.string("SELECT count(*) FROM browser_logins"), "0")
    }

    /// The CLI finds the owner's Done and the cookies after the step.
    func testSigninDoneWhileSealedIsSaved() async throws {
        let page = try await fixture()
        try await openSignin(page)
        page.host.sealConnectRun(7)
        let cookie = try XCTUnwrap(HTTPCookie(properties: [
            .name: "sid", .value: "1", .domain: BoundaryFixture.allowed, .path: "/", .expires: Date.now.addingTimeInterval(3600)
        ]))
        await page.view.configuration.websiteDataStore.httpCookieStore.setCookie(cookie)
        page.instance.endSignin(.done)
        page.host.unsealConnectRun(7)
        let state = try await page.command("login_state")
        XCTAssertEqual(state.text("state"), "done", state.line)
        XCTAssertEqual(state.text("ref"), "connect:7")
        let cookies = try await page.command("cookies", ["host": BoundaryFixture.allowed])
        XCTAssertNil(cookies.error)
        XCTAssertTrue(cookies.line.contains(#""sid""#), cookies.line)
    }

    // MARK: - Failures

    /// Better no browser than a page with the secret in an agent's browser.
    func testPageThatCannotBeEndedTakesTheBrowserWithIt() async throws {
        let page = try await fixture(endPage: Selector(("noSuchWayToEndAPage")))
        var ended: [Int64] = []
        page.host.onConnectRunEnded = { ended.append($0) }
        let grant = try XCTUnwrap(page.instance.grant?.id)
        page.host.sealConnectRun(7)
        page.host.unsealConnectRun(7)
        XCTAssertEqual(ended, [7])
        XCTAssertFalse(page.host.connectRunHasBrowser(7))
        XCTAssertEqual(page.instance.closed?.code, .closed)
        await eventually("its grant is over") { (try? page.space.endedAt(grant)) != nil }
        let answer = try await page.command("read")
        XCTAssertEqual(answer.error?.code, .unknownKey)
    }

    /// The first crash loads the page again and the seal stays; the second ends the browser.
    func testCrashWhileSealed() async throws {
        let page = try await fixture()
        var ended: [Int64] = []
        page.host.onConnectRunEnded = { ended.append($0) }
        page.host.sealConnectRun(7)
        page.view.navigationDelegate?.webViewWebContentProcessDidTerminate?(page.view)
        assertHeld(page, "a crash")
        assertSealed(try await page.command("read", ["mode": "text"]))
        page.view.navigationDelegate?.webViewWebContentProcessDidTerminate?(page.view)
        XCTAssertFalse(page.host.connectRunHasBrowser(7))
        XCTAssertEqual(ended, [7])
        page.host.unsealConnectRun(7)
        XCTAssertEqual(ended, [7], "an unseal that comes after is nothing")
    }

    /// The run ends in the middle of the step: the browser goes, seal and all.
    func testRunEndWhileSealed() async throws {
        let page = try await fixture()
        page.host.sealConnectRun(7)
        page.host.endConnectRun(7)
        XCTAssertNotNil(page.instance.closed)
        page.host.unsealConnectRun(7)
        XCTAssertFalse(page.host.connectRunHasBrowser(7))
    }

    /// Retired in the middle of the step: the page of the step goes, the browser stays the owner's.
    func testUnsealOfARetiredRunLeavesTheWheelWithTheOwner() async throws {
        let page = try await fixture()
        page.host.sealConnectRun(7)
        page.host.retireConnectRun(7)
        page.host.unsealConnectRun(7)
        XCTAssertFalse(page.instance.isSealed)
        XCTAssertTrue(try page.boundary.isAfterOwnersStep)
        XCTAssertEqual(page.instance.wheel.holder, .owner)
        XCTAssertTrue(page.host.connectRunHasBrowser(7))
    }
}

private extension WKWebView {
    /// Tells the test, then ends the page as the app does.
    @objc func sealTestEndPage() {
        BrowserSealTests.onEndPage()
        perform(BrowserBoundary.endPage)
    }
}
