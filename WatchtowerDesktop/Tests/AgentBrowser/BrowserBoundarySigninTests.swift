import WatchtowerTestSupport
import WebKit
import XCTest
@testable import WatchtowerDesktop

/// Pages outside the grant (spec 3): they open for the owner's wheel or an open sign-in,
/// never for the agent, and end when the owner's turn does.
@MainActor
final class BrowserBoundarySigninTests: XCTestCase {
    private var page: BoundaryFixture!
    private var made: [BoundaryFixture] = []

    private static let secret = "<title>SECRET title</title><p>SECRET text</p><script>document.cookie = 'SECRET=1'</script>"

    override func setUp() async throws { page = try await make() }

    override func tearDown() async throws {
        made.forEach { $0.end() }
        made = []
        page = nil
    }

    private func make(
        wheelClock: any Clock<Duration> = ContinuousClock(),
        redirect: ((WKNavigationAction) -> BrowserBoundary.Redirect)? = nil,
        endPage: Selector? = nil
    ) async throws -> BoundaryFixture {
        let page = try await BoundaryFixture(wheelClock: wheelClock, redirect: redirect, endPage: endPage)
        made.append(page)
        return page
    }

    private func count(_ request: String, _ page: BoundaryFixture? = nil) -> Int {
        (page ?? self.page).proxy.requests.filter { $0 == "GET " + request }.count
    }

    private func openSignin(_ page: BoundaryFixture? = nil, line: UInt = #line) async throws {
        let answer = try await (page ?? self.page).command("login_open", ["host": BoundaryFixture.allowed, "ref": "ask:1"])
        XCTAssertNil(answer.error, line: line)
    }

    // MARK: - Where the owner goes

    /// What an address that is let through leads to is judged as well.
    func testOwnerRedirectToAClosedAddressBlocked() async throws {
        page.instance.wheel.takeOver()
        for (address, name, contact) in [
            ("http://127.0.0.1/x", "127.0.0.1", " 127.0.0.1"), ("http://nas/x", "nas", " nas"),
            ("http://accounts.example.net:8443/x", "accounts.example.net:8443", ":8443")
        ] {
            page.proxy.serve(BoundaryFixture.foreign + "/in", .redirect(address))
            try page.go(BoundaryFixture.foreignPage)
            try await page.assertBlocked(name)
            let reason = try await page.blockedReason()
            XCTAssertEqual(
                reason, "This browser opens public sites only: no addresses on this Mac or your network, no other ports."
            )
            page.assertNotContacted(contact)
            try await page.show("/start")
        }
    }

    /// The owner's machine and network are closed to him too.
    func testOwnerCannotOpenAnIPLiteral() async throws {
        page.instance.wheel.takeOver()
        for host in ["192.0.2.1", "127.0.0.1", "[2001:db8::1]"] {
            try page.go("http://\(host)/")
            try await page.assertBlocked(host.trimmingCharacters(in: CharacterSet(charactersIn: "[]")))
            let reason = try await page.blockedReason()
            XCTAssertEqual(
                reason, "This browser opens public sites only: no addresses on this Mac or your network, no other ports."
            )
            page.assertNotContacted(host)
        }
    }

    func testForeignPageLoadsForTheOwnerDuringASignin() async throws {
        page.proxy.serve(BoundaryFixture.foreign + "/next", .html("next"))
        try await page.signinSentToForeign("<a id=a href='/next'>Next</a>")
        XCTAssertNil(try page.boundary.blockedURL)
        try await page.run("a.click()")
        await page.shown("http://accounts.example.net/next")
        XCTAssertTrue(page.instance.wheel.isOnForeignPage())
    }

    /// The agent's own `open` is judged by the grant, whoever has the wheel.
    func testAgentOpenOfAForeignHostRefusedDuringSignin() async throws {
        try await openSignin()
        for isOwners in [false, true] {
            if isOwners { page.instance.wheel.takeOver() }
            let answer = try await page.command("open", ["url": BoundaryFixture.foreignPage])
            XCTAssertEqual(answer.error?.code, .outsideGrant, answer.line)
        }
        page.assertNotContacted(BoundaryFixture.foreign)
    }

    // MARK: - The turn ends

    private enum Ending: CaseIterable {
        case giveBack, done, cancel, clear, cookies
    }

    private func end(_ page: BoundaryFixture, _ ending: Ending, line: UInt = #line) async throws {
        switch ending {
        case .giveBack: page.instance.wheel.giveBack()
        case .done: page.instance.endSignin(.done)
        case .cancel: page.instance.endSignin(.cancelled)
        case .clear:
            let answer = try await page.command("login_state", ["clear": "ask:1"])
            XCTAssertEqual(answer.text("state"), "none", line: line)
        case .cookies:
            let jar = page.view.configuration.websiteDataStore.httpCookieStore
            for number in 0..<280 {
                let cookie = try XCTUnwrap(BrowserCookie(
                    name: "c\(number)", value: String(repeating: "a", count: 4000), domain: BoundaryFixture.allowed, path: "/",
                    expires: -1, httpOnly: false, secure: false, sameSite: "Lax"
                ).http)
                await jar.setCookie(cookie)
            }
            let answer = try await page.command("cookies", ["host": BoundaryFixture.allowed])
            XCTAssertTrue(answer.error?.message.contains("are too large to save") ?? false, answer.line, line: line)
        }
    }

    /// The page says that it was closed, and the next command finds nothing of the other.
    private func assertNothingLeft(_ page: BoundaryFixture, line: UInt = #line) async throws {
        XCTAssertFalse(try page.boundary.isOnForeignPage, line: line)
        XCTAssertTrue(page.instance.wheel.isFree, line: line)
        for cmd in ["read", "screenshot", "eval"] {
            let answer = try await page.command(cmd, cmd == "eval" ? ["js": "document.documentElement.outerHTML + document.cookie"] : [:])
            XCTAssertFalse(answer.line.contains("SECRET"), answer.line, line: line)
        }
        try await page.assertClosed(line: line)
    }

    func testForeignPageClosedWhenWheelReturns() async throws {
        for ending in [Ending.giveBack, .done, .cancel] {
            let page = try await make()
            if ending != .giveBack { try await openSignin(page) }
            try await page.visitForeign(Self.secret)
            try await end(page, ending)
            try await assertNothingLeft(page)
            let requests = count("accounts.example.net/in", page)
            // Nor does the agent get it back.
            try page.go(BoundaryFixture.foreignPage)
            try await page.assertBlocked(BoundaryFixture.foreign)
            let reason = try await page.blockedReason()
            XCTAssertEqual(reason, "This browser opens only the sites you allowed, and this one is not among them.")
            XCTAssertEqual(count("accounts.example.net/in", page), requests)
            XCTAssertNil(page.instance.closed)
        }
    }

    /// No time runs on a foreign page, but it does while one is on its way.
    func testForeignPageOnItsWayClosedWhenTheTimeIsOver() async throws {
        let clock = TowerTestClock()
        let page = try await make(wheelClock: clock)
        try await page.show("/start")
        try await page.startForeign()
        await eventually("the time runs") { clock.hasSleeper(at: .seconds(120)) }
        clock.advance(by: .seconds(120))
        await eventually("the wheel is back") { page.instance.wheel.holder == .agent }
        page.proxy.release()
        try await assertNothingLeft(page)
    }

    /// The site itself sends the browser on, so the agent has the wheel all the time.
    func testSigninEndsWithoutATouch() async throws {
        for ending in [Ending.done, .cancel, .clear, .cookies] {
            for held in [false, true] {
                let page = try await make()
                try await page.signinSentToForeign(Self.secret, held: held)
                try await end(page, ending)
                if held { page.proxy.release() }
                try await assertNothingLeft(page)
                XCTAssertEqual(count("accounts.example.net/in", page), 1, "\(ending)")
            }
        }
    }

    /// The CLI takes the result while the owner looks around: his page stays his.
    func testClearLeavesTheOwnersPageUntilGiveBack() async throws {
        try await page.signinSentToForeign()
        page.instance.wheel.takeOver()
        try await end(page, .clear)
        XCTAssertNil(try page.boundary.closedURL)
        XCTAssertEqual(page.view.url?.absoluteString, BoundaryFixture.foreignPage)
        page.instance.wheel.giveBack()
        try await page.assertClosed()
    }

    func testGiveBackStopsAForeignLoadOnItsWay() async throws {
        try await page.show("/start")
        try await page.startForeign()
        page.instance.wheel.giveBack()
        XCTAssertEqual(try page.boundary.closedURL?.host(), BoundaryFixture.foreign, "at once")
        page.proxy.release()
        try await page.assertClosed()
        XCTAssertFalse(page.view.backForwardList.backList.contains { $0.url.host() == BoundaryFixture.foreign })
    }

    /// Were the return itself to miss it: the answer and the commit ask for the wheel anew.
    func testLateForeignCommitIsRefused() async throws {
        try await page.show("/start")
        let committed = try page.boundary.loads.committed
        try await page.startForeign()
        let onReturn = page.instance.wheel.onReturn
        page.instance.wheel.onReturn = {}
        page.instance.wheel.giveBack()
        page.proxy.release()
        await eventually("the answer is refused") { !page.view.isLoading }
        XCTAssertEqual(try page.boundary.loads.committed, committed)
        XCTAssertEqual(try page.boundary.shown?.path(), "/start")

        page.instance.wheel.onReturn = onReturn
        try await page.visitForeign(Self.secret)
        page.instance.wheel.onReturn = {}
        page.instance.wheel.giveBack()
        // As if WebKit told of the page only now.
        try page.boundary.webView(page.view, didCommit: nil)
        try await assertNothingLeft(page)
    }

    func testCloseStopsAForeignLoadOnItsWay() async throws {
        try await page.show("/start")
        try await page.startForeign()
        let committed = try page.boundary.loads.committed
        page.instance.close(.init(.closed, "stop"))
        page.proxy.release()
        try page.go(BoundaryFixture.foreignPage)
        await eventually("nothing loads") { !page.view.isLoading }
        XCTAssertEqual(try page.boundary.loads.committed, committed)
        XCTAssertEqual(count("accounts.example.net/in"), 1)
    }

    /// Done ends the owner's turn, and with it all that could still open: the page's own
    /// move as well, and after a new take the page that was closed.
    func testNothingForeignLoadsAfterDone() async throws {
        try await openSignin()
        try await page.show("/start")
        page.instance.wheel.takeOver()
        page.instance.endSignin(.done)
        try await page.run("location.href = '\(BoundaryFixture.foreignPage)'")
        try await page.assertBlocked(BoundaryFixture.foreign)
        page.assertNotContacted(BoundaryFixture.foreign)

        page.instance.wheel.takeOver()
        XCTAssertEqual(try page.boundary.blockedURL?.host(), BoundaryFixture.foreign, "a take opens nothing by itself")
        page.assertNotContacted(BoundaryFixture.foreign)
    }

    func testTakeOverAfterASigninShowsNoForeignPage() async throws {
        try await page.signinSentToForeign()
        page.instance.endSignin(.done)
        page.instance.wheel.takeOver()
        try await page.assertClosed()
        XCTAssertEqual(count("accounts.example.net/in"), 1)
    }

    /// The process of the foreign page dies: what comes back is the page of the grant.
    func testCrashOnAForeignPageReloadsTheGrantedOne() async throws {
        try await page.show("/start")
        try await page.visitForeign()
        page.instance.webContentProcessDidTerminate()
        await eventually("the page of the grant loads again") { count("allowed.example.com/start") == 2 }
        await page.shown("http://allowed.example.com/start")
        XCTAssertEqual(count("accounts.example.net/in"), 1)
        XCTAssertNil(page.instance.closed)
    }

    // MARK: - A WebKit that cannot end a page

    /// What a script left in the page could watch the sign-in: where the page cannot be
    /// ended, none opens, and the page stays.
    func testNoSigninOpensOverAScriptThatCannotBeEnded() async throws {
        let page = try await make(endPage: NSSelectorFromString("_notThere"))
        try await page.show("/start", "<script>var old = 1</script>")
        let boundary = try page.boundary
        boundary.scriptEnds(boundary.scriptBegins())
        XCTAssertTrue(boundary.scriptRan)
        let answer = try await page.command("login_open", ["host": BoundaryFixture.allowed, "ref": "ask:1"])
        XCTAssertEqual(answer.error?.code, .failed)
        XCTAssertEqual(answer.error?.message, "this macOS does not let Watchtower close the page before a sign-in")
        XCTAssertNil(page.instance.signin)
        XCTAssertFalse(boundary.ownerMayRoam)
        let old = try await page.text("typeof old + location.pathname")
        XCTAssertEqual(old, "number/start")
        XCTAssertEqual(count("allowed.example.com/start", page), 1)
    }

    /// The page a form brought, a script of the agent ran in, and a sign-in for its host:
    /// the page ends without its form being sent again, and the sign-in address loads in
    /// its place rather than an empty page.
    func testSigninOverAFormResultLoadsTheSigninAddress() async throws {
        page.host.commands.signinAddress = { URL(string: "http://\($0)/signin") }
        page.proxy.serve("allowed.example.com/signin", .html("Sign in here"))
        page.proxy.serve("allowed.example.com/sent", .html("done"))
        try await page.show("/form", "<form id=f method=post action='http://allowed.example.com/sent'><input name=a value=1></form>")
        try await page.run("f.submit()")
        await page.shown("http://allowed.example.com/sent")
        let boundary = try page.boundary
        boundary.scriptEnds(boundary.scriptBegins())
        XCTAssertTrue(boundary.scriptRan)
        try await openSignin()
        await page.shown("http://allowed.example.com/signin")
        let text = try await page.text("document.body.textContent")
        XCTAssertEqual(text, "Sign in here")
        XCTAssertNotNil(page.instance.signin)
        XCTAssertEqual(page.proxy.requests.filter { $0.hasSuffix("allowed.example.com/sent") }, ["POST allowed.example.com/sent"])
    }

    /// What could not be closed again does not open: by address, click, sign-in or Back.
    func testNoForeignPageOpensWithoutTheWayToEndIt() async throws {
        for keepsPages in [false, true] {
            let page = try await make(endPage: keepsPages ? nil : NSSelectorFromString("_notThere"))
            let boundary = try page.boundary
            if keepsPages {
                // An entry to go back to, from before it could no longer be closed.
                try await page.visitForeign()
                let preferences = page.view.configuration.preferences
                XCTAssertFalse(BrowserLockdown.keepsPages(preferences))
                XCTAssertTrue(BrowserLockdown.keepsPages(preferences, getter: NSSelectorFromString("_notThere")), "it does not tell")
                BrowserLockdown.setKeepsPages(true, in: preferences)
                XCTAssertTrue(BrowserLockdown.keepsPages(preferences))
            }
            XCTAssertFalse(boundary.canCloseSites)
            page.instance.wheel.takeOver()
            let before = count("accounts.example.net/in", page)
            func assertRefused(_ how: String, line: UInt = #line) async throws {
                try await page.assertBlocked(BoundaryFixture.foreign, line: line)
                let reason = try await page.blockedReason()
                XCTAssertEqual(reason, """
                    This macOS does not let Watchtower close pages of other sites, so this browser opens only the sites \
                    the agent works on.
                    """, how, line: line)
                XCTAssertEqual(count("accounts.example.net/in", page), before, how, line: line)
            }
            try await page.show("/links", "<a id=a href='\(BoundaryFixture.foreignPage)'>x</a>")
            if keepsPages {
                page.view.goBack()
                try await assertRefused("back")
                try await page.show("/links", "<a id=a href='\(BoundaryFixture.foreignPage)'>x</a>")
            }
            try page.go(BoundaryFixture.foreignPage)
            try await assertRefused("typed")
            try await page.show("/links", "<a id=a href='\(BoundaryFixture.foreignPage)'>x</a>")
            try await page.run("a.click()")
            try await assertRefused("click")
            page.instance.wheel.giveBack()

            page.host.commands.signinAddress = { URL(string: "http://\($0)/") }
            page.proxy.serve("allowed.example.com/", .redirect(BoundaryFixture.foreignPage))
            try await openSignin(page)
            try await assertRefused("sign-in")
            page.instance.endSignin(.done)
            page.instance.forgetSignin()

            XCTAssertNil(page.instance.closed)
            XCTAssertEqual(page.instance.crashes, 0)
            try await page.show("/agent")
            page.instance.wheel.takeOver()
            try await page.show("/owner")
        }
    }

    // MARK: - The grant

    /// Watchtower closes and starts again: the grant ended, and all of the sign-in with it.
    func testRestartKeepsNothingOfASignin() async throws {
        try await page.signinSentToForeign(Self.secret)
        page.host.stop()
        let proxy = page.proxy
        let next = page.space.host { $0.makeDataStore = { proxy.dataStore() } }
        defer { next.stop() }
        try next.start()
        await next.started()
        XCTAssertNotNil(try page.space.string("SELECT ended_at FROM browser_grants ORDER BY id DESC LIMIT 1"))
        let client = try await page.space.client()
        _ = try await client.ensure()
        let instance = try XCTUnwrap(next.instance(for: page.key))
        let boundary = try XCTUnwrap(instance.boundary as? BrowserBoundary)
        XCTAssertNil(instance.signin)
        XCTAssertEqual(instance.wheel.holder, .agent)
        XCTAssertNil(boundary.closedURL)
        XCTAssertFalse(boundary.ownerMayRoam)
        XCTAssertFalse(instance.webView.configuration.websiteDataStore.isPersistent)
        let cookies = await instance.webView.configuration.websiteDataStore.httpCookieStore.allCookies()
        XCTAssertEqual(cookies, [])
        instance.wheel.takeOver()
        try boundary.load(BoundaryFixture.url(BoundaryFixture.foreignPage))
        await eventually("the empty page is there") { !instance.webView.isLoading }
        XCTAssertEqual(instance.webView.url?.absoluteString, "about:blank", "it opened without a grant")
        XCTAssertEqual(count("accounts.example.net/in"), 1)
    }

    func testApplyTakesOnlyTheDomainsInForce() async throws {
        for domains in [["other.example.net"], ["allowed.example.com", "other.example.net"], []] {
            do {
                try await page.boundary.apply(domains: domains)
                XCTFail("it was applied")
            } catch { XCTAssertEqual((error as? BrowserWire.Failure)?.code, .noGrant) }
        }
        try await page.boundary.apply(domains: ["allowed.example.com"])
    }
}
