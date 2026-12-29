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

    private func fixture(
        endPage: Selector? = nil, redirect: ((WKNavigationAction) -> BrowserBoundary.Redirect)? = nil
    ) async throws -> BoundaryFixture {
        let page = try await BoundaryFixture(connect: 7, wheelClock: clock, redirect: redirect, endPage: endPage)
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
            ("act", ["ref": "o1", "action": "click"]), ("cookies", ["host": "allowed.example.com"]),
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
        let open = try await heldOpen(page, .init(body: "Next", held: true))
        page.host.sealConnectRun(7)
        assertSealed(try await open.value)
        // Not the next command's answer either.
        page.proxy.release()
        assertSealed(try await page.command("read", ["mode": "text"], id: 2))
    }

    // MARK: - What the agent began

    private static let foreign = BrowserProxy.Reply(status: 302, headers: ["Location": BoundaryFixture.foreignPage], held: true)

    /// The agent opens a page whose answer is held.
    private func heldOpen(
        _ page: BoundaryFixture, _ reply: BrowserProxy.Reply, line: UInt = #line
    ) async throws -> Task<CommandAnswer, Error> {
        page.proxy.serve(BoundaryFixture.allowed + "/hop", reply)
        let open = Task { try await page.command("open", ["url": "http://allowed.example.com/hop"]) }
        await eventually("the page is on its way", line: line) { page.proxy.requests.contains("GET allowed.example.com/hop") }
        return open
    }

    /// The page of before the seal is there, and nobody went to the foreign site.
    private func assertStayed(_ page: BoundaryFixture, _ what: String, line: UInt = #line) async throws {
        try await page.settle(line: line)
        page.assertNotContacted(BoundaryFixture.foreign, line: line)
        XCTAssertEqual(page.view.url?.absoluteString, "http://allowed.example.com/page", what, line: line)
        XCTAssertEqual(try page.boundary.foreignLoads, 0, what, line: line)
        let shown = try await page.text("document.getElementById('secret').textContent")
        XCTAssertEqual(shown, "client-secret-value", what, line: line)
        assertHeld(page, what, line: line)
    }

    /// The wheel is the owner's now, but the page on its way is not his move.
    func testSealStopsAPageOnItsWay() async throws {
        for isTaken in [false, true] {
            let page = try await fixture()
            let open = try await heldOpen(page, Self.foreign)
            if isTaken { page.instance.wheel.takeOver() }
            page.host.sealConnectRun(7)
            guard case .lost = try page.boundary.loads.asked.fate else { return XCTFail("the load goes on") }
            assertSealed(try await open.value)
            page.proxy.release()
            try await assertStayed(page, isTaken ? "the owner had the wheel" : "the agent had the wheel")
        }
    }

    /// The same for one that the page began, after a click of the agent's say.
    func testSealStopsAPageThatThePageAskedFor() async throws {
        let page = try await fixture()
        page.proxy.serve(BoundaryFixture.allowed + "/hop", Self.foreign)
        try await page.run("location.href = '/hop'")
        await eventually("the page is on its way") { page.proxy.requests.contains("GET allowed.example.com/hop") }
        page.host.sealConnectRun(7)
        page.proxy.release()
        try await assertStayed(page, "")
    }

    /// The seal falls while WebKit asks about the redirect: the wheel is the owner's by the
    /// time of the answer.
    func testSealAtTheRedirectItself() async throws {
        var seal: () -> Void = {}
        let page = try await fixture { action in
            if action.request.url?.host() == BoundaryFixture.foreign { seal() }
            return action.redirect
        }
        seal = { [host = page.host] in host.sealConnectRun(7) }
        let open = try await heldOpen(page, Self.foreign)
        page.proxy.release()
        assertSealed(try await open.value)
        try await assertStayed(page, "")
    }

    /// The same where WebKit does not say what a redirect is. One of a link that the agent
    /// clicked has the link's type, so the type alone does not make it the owner's.
    func testSealRefusesWhatMayBeARedirect() async throws {
        for isLink in [false, true] {
            var seal: () -> Void = {}, types: [WKNavigationType] = []
            let page = try await fixture { action in
                if action.request.url?.host() == BoundaryFixture.foreign {
                    types.append(action.navigationType)
                    seal()
                }
                return .unknown
            }
            seal = { [host = page.host] in host.sealConnectRun(7) }
            page.proxy.serve(BoundaryFixture.allowed + "/hop", Self.foreign)
            if isLink {
                try await page.run("const link = document.createElement('a'); link.href = '/hop'; document.body.append(link); link.click()")
            } else {
                try page.go("http://allowed.example.com/hop")
            }
            await eventually("the page is on its way") { page.proxy.requests.contains("GET allowed.example.com/hop") }
            page.proxy.release()
            await eventually("WebKit asks about the redirect") { !types.isEmpty }
            XCTAssertEqual(types.first, isLink ? .linkActivated : .other)
            try await assertStayed(page, isLink ? "a link" : "an address")
        }
    }

    /// There the owner still goes where he wants: by an address and by a link.
    func testOwnerMovesOnWhereRedirectsAreUnknown() async throws {
        for isLink in [false, true] {
            let page = try await fixture { _ in .unknown }
            try await page.show("/start", "<a href='\(BoundaryFixture.foreignPage)' style='position:fixed;inset:0'>next</a>")
            page.proxy.serve(BoundaryFixture.foreign + "/in", .html("Sign in"))
            let open = try await heldOpen(page, .init(body: "", held: true))
            page.host.sealConnectRun(7)
            assertSealed(try await open.value)
            let window = page.window()
            defer { window.contentView = nil }
            if isLink { try page.click(in: window) } else { try page.go(BoundaryFixture.foreignPage) }
            await page.shown(BoundaryFixture.foreignPage)
            assertHeld(page, isLink ? "a link" : "an address")
        }
    }

    /// What the owner began goes on, and his next page may lead to another site.
    func testSealLeavesTheOwnersPageOnItsWay() async throws {
        let page = try await fixture()
        try await page.startForeign()
        page.host.sealConnectRun(7)
        page.proxy.release()
        await page.shown(BoundaryFixture.foreignPage)

        let other = try await fixture()
        let open = try await heldOpen(other, .init(body: "", held: true))
        other.host.sealConnectRun(7)
        assertSealed(try await open.value)
        other.proxy.serve(BoundaryFixture.allowed + "/sso", .redirect(BoundaryFixture.foreignPage))
        try other.go("http://allowed.example.com/sso")
        await other.shown(BoundaryFixture.foreignPage)
        assertHeld(other, "his own page")
    }

    /// A page that a script of the agent's ran in ends before the owner has the wheel: one
    /// that still runs, and one that left something behind.
    func testSealEndsAPageWithTheAgentsScript() async throws {
        for isRunning in [true, false] {
            for endPage in [nil, Selector(("noSuchWayToEndAPage"))] {
                let page = try await fixture(endPage: endPage), boundary = try page.boundary
                let script = boundary.scriptBegins()
                try await page.run("window.old = 1; setInterval(() => fetch('/tick'), 20)")
                if !isRunning { boundary.scriptEnds(script) }
                await eventually("the script runs") { page.proxy.contacted("/tick") }
                let process = page.webProcess, asked = boundary.loads.asked.id
                page.host.sealConnectRun(7)
                assertHeld(page, "at once")
                guard boundary.loads.asked.id == asked + 1 else { return XCTFail("no other page was asked for") }
                await eventually("an empty page is there") { page.view.url?.absoluteString == "about:blank" && !page.view.isLoading }
                let old = try await page.text("typeof old")
                XCTAssertEqual(old, "undefined")
                if endPage == nil {
                    XCTAssertNotEqual(page.webProcess, process, "its process ended")
                    XCTAssertFalse(boundary.scriptRan)
                }
                XCTAssertEqual(page.instance.crashes, 0, "that is no crash")
                XCTAssertNil(page.instance.closed)
                boundary.scriptEnds(script)
            }
        }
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

    /// Only the owner's own input starts the 900 s over.
    func testSealDoesNotExtendTheSignin() async throws {
        let page = try await fixture()
        try await openSignin(page)
        await clock.waitForSleeper(at: .seconds(900))
        clock.advance(by: .seconds(600))
        page.host.sealConnectRun(7)
        XCTAssertEqual(page.instance.wheel.holder, .owner)
        guard clock.hasSleeper(at: .seconds(900)) else { return XCTFail("the seal started the time over") }
        clock.advance(by: .seconds(299))
        XCTAssertEqual(page.instance.signin?.state, .open)
        clock.advance(by: .seconds(1))
        await eventually("the sign-in is cancelled 900 s after it opened") { page.instance.signin?.state == .cancelled }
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
        XCTAssertFalse(page.view.canGoBack)
        XCTAssertFalse(page.view.canGoForward)
        let next = try await page.open(html: "Next", at: "/next")
        XCTAssertNil(next.error)
        XCTAssertFalse(boundary.isAfterOwnersStep)
        XCTAssertFalse(page.view.backForwardList.backList.contains { $0.url.path() == "/page" }, "the page of the step")
        let panel = BrowserPanelModel(key: Self.key, host: page.host)
        XCTAssertFalse(panel.canGoBack)
        try await page.run("history.back()")
        try await page.settle()
        XCTAssertEqual(page.view.url?.absoluteString, "http://allowed.example.com/next")
    }

    /// A host with a socket and no browser.
    private func empty() async throws -> (host: BrowserHost, space: BrowserWorkspace) {
        let space = try BrowserWorkspace()
        let host = space.host()
        spare = (space, host)
        try host.start()
        await host.started()
        return (host, space)
    }

    /// The step began before the browser was there.
    func testSealIsKeptForTheBrowserOfALiveRun() async throws {
        let (host, space) = try await empty()
        let client = try await space.connectClient(7, on: host)
        host.sealConnectRun(7)
        XCTAssertFalse(host.connectRunHasBrowser(7))
        let id = try await client.ensure()
        let instance = try XCTUnwrap(host.instance(for: Self.key))
        XCTAssertTrue(instance.isSealed)
        XCTAssertEqual(instance.wheel.holder, .owner)
        let grant = try space.grant(Self.key, instance: id, granted: [BoundaryFixture.allowed]).id
        let install = #"{"grant_id":\#(grant),"cookies":[]}"#
        for (cmd, args) in [("status", "{}"), ("read", "{}"), ("install_grant", install)] {
            assertSealed(CommandAnswer(response: try await client.call(cmd, args: args)), cmd)
        }
        // A second run has nothing of it.
        _ = try await space.connectClient(8, on: host).ensure()
        XCTAssertEqual(host.instance(for: .connect(8))?.isSealed, false)

        // Never a page nor a grant in it, and the unseal works all the same.
        host.unsealConnectRun(7)
        XCTAssertNil(instance.closed)
        XCTAssertFalse(instance.isSealed)
        XCTAssertEqual(instance.wheel.holder, .agent)
        let installed = try await client.call("install_grant", args: install)
        XCTAssertNil(installed.error)
    }

    /// The step was over before the browser came.
    func testUnsealClearsAKeptSeal() async throws {
        let (host, space) = try await empty()
        let client = try await space.connectClient(7, on: host)
        host.sealConnectRun(7)
        host.unsealConnectRun(7)
        _ = try await client.ensure()
        let instance = try XCTUnwrap(host.instance(for: Self.key))
        XCTAssertFalse(instance.isSealed)
        // An unseal without a seal takes nothing away.
        host.unsealConnectRun(7)
        XCTAssertNil(instance.closed)
        XCTAssertEqual(instance.wheel.holder, .agent)
    }

    func testSealOfARunThatIsNotLiveDoesNothing() async throws {
        let (host, space) = try await empty()
        // Sealed before it was known: nothing is kept.
        host.sealConnectRun(8)
        XCTAssertFalse(host.connectRuns.isSealed(8))
        _ = try await space.connectClient(8, on: host).ensure()
        XCTAssertEqual(host.instance(for: .connect(8))?.isSealed, false)
        for (run, over) in [(Int64(7), host.endConnectRun), (9, host.retireConnectRun)] {
            host.registerConnectRun(run, token: BrowserWorkspace.token(run))
            host.sealConnectRun(run)
            XCTAssertTrue(host.connectRuns.isSealed(run))
            over(run)
            XCTAssertFalse(host.connectRuns.isSealed(run), "it goes with the run")
            host.sealConnectRun(run)
            XCTAssertFalse(host.connectRuns.isSealed(run))
            host.unsealConnectRun(run)
            XCTAssertFalse(host.connectRunHasBrowser(run))
        }
        // A retired one's browser is the owner's already.
        host.retireConnectRun(8)
        host.sealConnectRun(8)
        XCTAssertEqual(host.instance(for: .connect(8))?.isSealed, false)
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
        var ended: [Int64] = [], isInUnseal = false
        page.host.onConnectRunEnded = { [host = page.host] run in
            XCTAssertTrue(isInUnseal, "before the unseal returns")
            XCTAssertFalse(host.connectRunHasBrowser(run))
            // The receiver may call back: the run is over for all of it.
            host.unsealConnectRun(run)
            host.endConnectRun(run)
            ended.append(run)
        }
        let grant = try XCTUnwrap(page.instance.grant?.id)
        page.host.sealConnectRun(7)
        isInUnseal = true
        page.host.unsealConnectRun(7)
        isInUnseal = false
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

    /// The page's process really goes in the middle of the step, which the app did not ask
    /// for: that counts, unlike the end of the page at the unseal.
    func testProcessThatDiesUnderTheSealIsACrash() async throws {
        let page = try await fixture()
        let (host, client) = try await bare { _ in }
        let bare = try XCTUnwrap(host.instance(for: Self.key))
        for (host, instance) in [(page.host, page.instance), (host, bare)] {
            var ended: [Int64] = []
            host.onConnectRunEnded = { ended.append($0) }
            host.sealConnectRun(7)
            for crashes in 1...2 {
                // Only a page that is there has a process to lose.
                if instance === bare { instance.webView.load(URLRequest(url: try BoundaryFixture.url("about:blank"))) }
                await eventually("a page is there") { !instance.webView.isLoading && instance.webView.url != nil }
                instance.webView.perform(BrowserBoundary.endPage)
                await eventually("crash \(crashes) is counted, granted: \(instance !== bare)") { instance.crashes == crashes }
                XCTAssertEqual(ended, crashes == 1 ? [] : [7])
            }
            XCTAssertEqual(instance.closed?.code, .crashed)
            XCTAssertFalse(host.connectRunHasBrowser(7))
        }
        _ = client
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
