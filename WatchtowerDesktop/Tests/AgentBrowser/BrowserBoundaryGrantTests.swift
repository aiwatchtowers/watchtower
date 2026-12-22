import WebKit
import XCTest
@testable import WatchtowerDesktop

/// The boundary and the life of a grant: before one, replacing one, a crash, the end.
@MainActor
final class BrowserBoundaryGrantTests: XCTestCase {
    private var page: BoundaryFixture!
    private var gate: BrowserGate?
    private var compileError: Error?

    private let allowed = "http://allowed.example.com"

    override func tearDown() async throws {
        gate?.open()
        page?.end()
        page = nil
    }

    private func open(_ domains: [String] = [BoundaryFixture.allowed], cookies: String = "") async throws {
        page = try await BoundaryFixture(domains, cookies: cookies) { [weak self] _, _ in
            await self?.gate?.pass()
            if let error = self?.compileError { throw error }
        }
    }

    private static let cookie = #"{"name":"login","value":"one","domain":"allowed.example.com","path":"/","expires":-1,"#
        + #""httpOnly":false,"secure":false,"sameSite":"Lax"}"#

    // MARK: - Before and after

    func testNothingLoadsBeforeAGrant() async throws {
        try await open([])
        try page.go(allowed + "/a")
        try page.boundary.load(BoundaryFixture.url(allowed + "/b"), for: .owner)
        await eventually("the view is done") { !page.view.isLoading }
        XCTAssertEqual(page.proxy.log, [])
    }

    /// A first grant whose rules cannot be compiled leaves the browser closed.
    func testFailedFirstInstallLeavesTheBrowserClosed() async throws {
        compileError = CocoaError(.featureUnsupported)
        try await open([])
        let response = try await page.install([BoundaryFixture.allowed])
        XCTAssertEqual(response.error?.code, .failed)
        XCTAssertNil(page.instance.grant)
        try page.go(allowed + "/a")
        try page.boundary.load(BoundaryFixture.url(allowed + "/b"), for: .owner)
        await eventually("the view is done") { !page.view.isLoading }
        XCTAssertEqual(page.proxy.log, [])
    }

    /// The end, by Stop or by Watchtower closing: the view kept by someone loads nothing.
    func testNothingLoadsAfterTheEnd() async throws {
        try await open()
        try await page.show("/start", "<script>setInterval(() => fetch('/tick'), 10)</script>")
        await eventually("the page runs") { page.proxy.contacted("/tick") }
        let view = page.view
        page.host.stop()
        await eventually("the page is gone") { view.url?.absoluteString == "about:blank" && !view.isLoading }
        try page.go(allowed + "/late")
        view.load(URLRequest(url: try BoundaryFixture.url(allowed + "/late")))
        await eventually("the view is done") { !view.isLoading }
        XCTAssertFalse(page.proxy.contacted("/late"))
        XCTAssertEqual(view.url?.absoluteString, "about:blank")
    }

    /// Stop while the rules are compiled: Stop wins.
    func testCloseOvertakesInstall() async throws {
        try await open([])
        let gate = BrowserGate()
        self.gate = gate
        let page = try XCTUnwrap(page)
        let install = Task { try await page.install([BoundaryFixture.allowed]) }
        await eventually("it compiles") { gate.arrived == 1 }
        page.instance.close(.init(.closed, "stopped"))
        gate.open()
        let response = try await install.value
        XCTAssertEqual(response.error?.code, .closed)
        XCTAssertNil(page.instance.grant)
        page.view.load(URLRequest(url: try BoundaryFixture.url(allowed + "/late")))
        await eventually("the view is done") { !page.view.isLoading }
        XCTAssertEqual(page.proxy.requests, [])
    }

    // MARK: - A newer grant

    /// No login and no page of the old grant: local storage, databases, cookies.
    func testReplacementLeavesNoLogin() async throws {
        try await open(cookies: Self.cookie)
        try await page.show("/login")
        try await page.run("localStorage.login = 'one'; document.cookie = 'page=one; max-age=9999'; indexedDB.open('login')")
        let before = try await page.text("localStorage.login + document.cookie.includes('login=one') + document.cookie.includes('page=one')")
        XCTAssertEqual(before, "onetruetrue")
        let old = page.view

        try await page.install([BoundaryFixture.allowed])
        XCTAssertFalse(page.view === old)
        XCTAssertNil(page.instance.lastAllowedURL)
        XCTAssertNotEqual(page.view.url?.path(), "/login")
        try await page.show("/login")
        let after = try await page.text("localStorage.login + '|' + document.cookie")
        XCTAssertEqual(after, "undefined|")
        let bases = try await page.view.callAsyncJavaScript("return (await indexedDB.databases()).length", contentWorld: .page)
        XCTAssertEqual(bases as? Int, 0)
        await eventually("the old page is gone") { old.url?.absoluteString == "about:blank" }
        XCTAssertNil(old.superview)
    }

    /// A response of the old grant arrives after the replacement: its cookie stays out.
    func testLateSetCookieIsIgnored() async throws {
        try await open()
        page.proxy.serve("allowed.example.com/slow", .init(headers: ["Set-Cookie": "late=one; Path=/; Max-Age=9999"], body: "x", held: true))
        try await page.show("/start", "<script>fetch('/slow')</script>")
        await eventually("it is asked for") { page.proxy.contacted("/slow") }
        try await page.install([BoundaryFixture.allowed])
        page.proxy.release()
        try await page.show("/start")
        try await page.settle()
        let cookies = await page.view.configuration.websiteDataStore.httpCookieStore.allCookies()
        XCTAssertEqual(cookies.map(\.name), [])
    }

    func testReplacementTakesTheNewDomains() async throws {
        try await open()
        try await page.install(["other.example.net"])
        try page.go("http://other.example.net/a")
        await page.shown("http://other.example.net/a")
        try page.go(allowed + "/a")
        try await page.assertBlocked("allowed.example.com")
        page.assertNotContacted("allowed.example.com")
    }

    /// The owner is elsewhere when the new grant comes: a foreign page on its way to him
    /// never gets there.
    func testReplacementStopsAForeignLoadOnItsWay() async throws {
        try await open()
        let old = page.view
        try await page.startForeign()
        try await page.install(["other.example.net"])
        page.proxy.release()
        XCTAssertFalse(page.view === old)
        XCTAssertEqual(page.instance.wheel.holder, .agent)
        try page.go("http://other.example.net/a")
        await page.shown("http://other.example.net/a")
        await eventually("the old view is done") { !old.isLoading }
        XCTAssertNotEqual(old.url?.host(), BoundaryFixture.foreign)
        XCTAssertNil(try page.boundary.closedURL)
        try page.go(BoundaryFixture.foreignPage)
        try await page.assertBlocked(BoundaryFixture.foreign)
        XCTAssertEqual(page.proxy.requests.filter { $0.contains(BoundaryFixture.foreign) }.count, 1)
    }

    func testFailedReplacementKeepsTheOldGrantAndPage() async throws {
        try await open(cookies: Self.cookie)
        try await page.show("/start")
        let (view, grant) = (page.view, page.instance.grant)
        compileError = CocoaError(.featureUnsupported)
        let response = try await page.install(["other.example.net"])
        XCTAssertEqual(response.error?.code, .failed)
        XCTAssertTrue(page.view === view)
        XCTAssertEqual(page.instance.grant, grant)
        let cookie = try await page.text("document.cookie")
        XCTAssertEqual(cookie, "login=one")
        XCTAssertEqual(page.view.url?.path(), "/start")
        try page.go("http://other.example.net/a")
        try await page.assertBlocked()
        page.assertNotContacted()
        try await page.show("/next")
    }

    /// While the new rules compile the old page works on.
    func testOldPageWorksWhileTheNewGrantIsPrepared() async throws {
        try await open()
        let gate = BrowserGate()
        self.gate = gate
        let page = try XCTUnwrap(page)
        let install = Task { try await page.install(["other.example.net"]) }
        await eventually("it compiles") { gate.arrived == 1 }
        try await page.show("/meanwhile")
        gate.open()
        let response = try await install.value
        XCTAssertNil(response.error)
        XCTAssertEqual(page.instance.grant?.domains, ["other.example.net"])
    }

    func testSameGrantAgainTouchesNothing() async throws {
        try await open()
        try await page.show("/start")
        try await page.run("localStorage.login = 'one'")
        let view = page.view
        let id = try XCTUnwrap(page.instance.grant?.id)
        let response = try await page.client.call("install_grant", args: #"{"grant_id":\#(id),"cookies":[\#(Self.cookie)]}"#)
        XCTAssertNil(response.error)
        XCTAssertTrue(page.view === view)
        let state = try await page.text("localStorage.login + '|' + document.cookie + '|' + location.pathname")
        XCTAssertEqual(state, "one||/start")
    }

    /// What shows `webView` is told of the new one.
    func testReplacementIsObservable() async throws {
        try await open()
        let changed = expectation(description: "the view changed")
        withObservationTracking { _ = page.instance.webView } onChange: { changed.fulfill() }
        try await page.install([BoundaryFixture.allowed])
        await fulfillment(of: [changed], timeout: 5)
    }

    // MARK: - Crashes

    /// The page is loaded again inside the boundary; the second crash ends the grant.
    func testCrashReloadsInsideTheBoundary() async throws {
        try await open()
        try await page.show("/start", "<img src='http://192.0.2.1/img'>")
        let view = page.view
        view.navigationDelegate?.webViewWebContentProcessDidTerminate?(view)
        await eventually("it is loaded again") { page.proxy.requests.filter { $0 == "GET allowed.example.com/start" }.count == 2 }
        await page.shown(allowed + "/start")
        try await page.settle()
        page.assertNotContacted()
        // The page moved outside meanwhile: the reload ends blocked.
        page.proxy.serve("allowed.example.com/start", .redirect("http://other.example.net/"))
        page.space.now += 61
        view.navigationDelegate?.webViewWebContentProcessDidTerminate?(view)
        try await page.assertBlocked()
        page.assertNotContacted()
        view.navigationDelegate?.webViewWebContentProcessDidTerminate?(view)
        await eventually("the grant ended") { page.host.instance(for: page.key) == nil }
        XCTAssertEqual(page.instance.closed?.code, .crashed)
    }

    /// An address on the network that the page asks for stays closed, before a crash and in
    /// the page that is loaded again.
    func testCrashDoesNotOpenTheNetwork() async throws {
        try await open()
        try await page.show("/start", "<img src='http://192.0.2.1/img'><img src='/seen'>")
        let seen = { self.page.proxy.requests.filter { $0 == "GET allowed.example.com/seen" }.count }
        await eventually("its images are asked for") { seen() == 1 }
        page.assertNotContacted("192.0.2.1")
        let view = page.view
        view.navigationDelegate?.webViewWebContentProcessDidTerminate?(view)
        await eventually("they are asked for again") { seen() == 2 }
        await page.shown(allowed + "/start")
        try await page.settle()
        page.assertNotContacted("192.0.2.1")
    }

    /// The old view is nobody's: its crash is not the new one's.
    func testCrashOfAReplacedViewCountsForNothing() async throws {
        try await open()
        let old = page.view, delegate = try page.boundary
        try await page.install([BoundaryFixture.allowed])
        for _ in 0..<2 { delegate.webViewWebContentProcessDidTerminate(old) }
        XCTAssertNil(page.instance.closed)
    }
}
