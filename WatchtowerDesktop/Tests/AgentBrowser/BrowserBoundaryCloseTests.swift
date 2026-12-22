import XCTest
@testable import WatchtowerDesktop

/// The end of a sign-in (spec §7.2): nothing that loaded under it goes on, in the
/// page, a frame or a socket.
@MainActor
final class BrowserBoundaryCloseTests: XCTestCase {
    private var page: BoundaryFixture!

    private let login = "http://login.example.net"

    override func setUp() async throws { page = try await BoundaryFixture() }

    override func tearDown() async throws {
        page?.end()
        page = nil
    }

    private func openSignin() async throws {
        try await page.boundary.allowSignin(host: "login.example.net")
        try await page.boundary.setSigninOpen(true)
    }

    private func count(_ request: String) -> Int { page.proxy.requests.filter { $0 == "GET " + request }.count }

    func testFrameOfASigninHostEnds() async throws {
        try await openSignin()
        page.proxy.serveSocket("login.example.net/socket")
        page.proxy.serve("login.example.net/frame", .html("<script>new WebSocket('ws://login.example.net/socket')</script>"))
        try await page.show("/start", "start<iframe src='\(login)/frame'></iframe>")
        await eventually("the frame lives") { page.proxy.openSockets.count == 1 }

        try await page.boundary.setSigninOpen(false)
        await eventually("the frame is gone") { page.proxy.openSockets.isEmpty }
        await page.shown("http://allowed.example.com/start")
        try await page.settle()
        XCTAssertEqual(count("allowed.example.com/start"), 2)
        XCTAssertEqual(count("login.example.net/frame"), 1, "it does not load again")
        XCTAssertEqual(page.proxy.openSockets, [])
        let text = try await page.text("document.body.innerText.trim()")
        XCTAssertEqual(text, "start")
        XCTAssertNil(try page.boundary.blockedURL)
    }

    /// The answer of the new load is held: what ran before it is over already.
    func testSocketToASigninHostEndsBeforeThePageIsBack() async throws {
        try await openSignin()
        page.proxy.serveSocket("login.example.net/socket")
        page.proxy.serve("allowed.example.com/start?q=1", .html("<script>var old = new WebSocket('ws://login.example.net/socket')</script>"))
        try page.go("http://allowed.example.com/start?q=1#part")
        await eventually("the socket is open") { page.proxy.openSockets.count == 1 }
        page.proxy.serve("allowed.example.com/start?q=1", .init(body: "<!doctype html>back", held: true))

        try await page.boundary.setSigninOpen(false)
        let old = try await page.text("typeof old")
        XCTAssertEqual(old, "undefined", "the page that was shown still runs")
        await eventually("the socket is gone") { page.proxy.openSockets.isEmpty }
        await eventually("it loads again") { count("allowed.example.com/start?q=1") == 2 }
        page.proxy.release()
        await page.shown("http://allowed.example.com/start?q=1#part")
        let text = try await page.text("document.body.innerText")
        XCTAssertEqual(text, "back")
        XCTAssertNil(page.instance.closed)
    }

    /// The end of the page is not a crash, which the second within a minute is not
    /// forgiven.
    func testClosingTwiceIsNoCrash() async throws {
        for _ in 0..<3 {
            try await openSignin()
            try await page.show("/start")
            try await page.boundary.setSigninOpen(false)
            await page.shown("http://allowed.example.com/start")
        }
        XCTAssertNil(page.instance.closed)
        XCTAssertEqual(count("allowed.example.com/start"), 6)
    }

    /// The address leads to the sign-in host by now: refused like any other.
    func testPageThatRedirectsOnItsWayBackIsBlocked() async throws {
        try await openSignin()
        try await page.show("/start")
        page.proxy.serve("allowed.example.com/start", .redirect(login + "/"))
        try await page.boundary.setSigninOpen(false)
        try await page.assertBlocked("login.example.net")
        page.assertNotContacted("login.example.net")
    }

    /// The blocked page was shown, or on its way, when the wheel went back.
    func testBlockedPageStaysBlocked() async throws {
        for isShown in [true, false] {
            try await openSignin()
            try await page.show("/start")
            try page.go("http://other.example.net/")
            if isShown { try await page.assertBlocked() }
            try await page.boundary.setSigninOpen(false)
            try await page.assertBlocked()
        }
    }

    /// A list without a host that was open closes that host.
    func testNarrowerListEndsThePage() async throws {
        try await page.boundary.allowSignin(host: "id.example.net")
        try await openSignin()
        page.proxy.serveSocket("login.example.net/socket")
        try await page.show("/start", "<script>new WebSocket('ws://login.example.net/socket')</script>")
        await eventually("the socket is open") { page.proxy.openSockets.count == 1 }
        try await page.boundary.apply(domains: ["allowed.example.com"], signin: ["id.example.net"], signinOpen: true)
        await eventually("the socket is gone") { page.proxy.openSockets.isEmpty }
        await page.shown("http://allowed.example.com/start")
        XCTAssertEqual(count("allowed.example.com/start"), 2)
    }

    /// A WebKit that cannot end the page opens no sign-in, for it could not be
    /// closed again.
    func testNoSigninOpensWithoutTheWayToEndAPage() async throws {
        let boundary = BrowserBoundary(
            instance: page.instance, store: page.space.store, endPage: NSSelectorFromString("_notThere")
        )
        let install = try await boundary.prepare(.init(id: 1, domains: ["allowed.example.com"], folder: ""), for: page.view)
        install()
        do {
            try await boundary.apply(domains: ["allowed.example.com"], signin: ["login.example.net"], signinOpen: true)
            XCTFail("it opened")
        } catch { XCTAssertEqual((error as? BrowserWire.Failure)?.code, .failed) }
        XCTAssertFalse(boundary.signinOpen)
    }

    // MARK: - Nothing to end

    private func assertStays(_ change: () async throws -> Void, line: UInt = #line) async throws {
        try await page.show("/start", "<script>var old = 1</script>", line: line)
        let before = count("allowed.example.com/start")
        try await change()
        try await page.settle(line: line)
        let old = try await page.text("typeof old")
        XCTAssertEqual(old, "number", line: line)
        XCTAssertEqual(count("allowed.example.com/start"), before, line: line)
    }

    func testNoSigninHostMeansNoReload() async throws {
        try await assertStays {
            try await page.boundary.setSigninOpen(true)
            try await page.boundary.setSigninOpen(false)
        }
        // Allowed, and never opened.
        try await page.boundary.allowSignin(host: "login.example.net")
        try await assertStays { try await page.boundary.setSigninOpen(false) }
    }

    /// The owner is filling in a form when one more host is allowed.
    func testOneMoreHostMeansNoReload() async throws {
        try await openSignin()
        try await assertStays { try await page.boundary.allowSignin(host: "id.example.net") }
    }
}
