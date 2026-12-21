import XCTest
@testable import WatchtowerDesktop

/// The end of the owner's turn (spec 3.1): nothing of a foreign page goes on, in the
/// page, a frame or a socket, and a page of the grant stays as it is.
@MainActor
final class BrowserBoundaryCloseTests: XCTestCase {
    private var page: BoundaryFixture!

    private let socket = "accounts.example.net/socket"
    private let opensSocket = "<script>var old = new WebSocket('ws://accounts.example.net/socket')</script>"

    override func setUp() async throws { page = try await BoundaryFixture() }

    override func tearDown() async throws {
        page.end()
        page = nil
    }

    private func count(_ request: String) -> Int { page.proxy.requests.filter { $0 == "GET " + request }.count }

    /// The frame of the foreign page, and what runs in it, ends before the call returns.
    func testFrameOfAForeignPageEnds() async throws {
        page.proxy.serveSocket(socket)
        page.proxy.serve("accounts.example.net/frame", .html(opensSocket))
        try await page.visitForeign("start<iframe src='/frame'></iframe>")
        await eventually("the frame lives") { page.proxy.openSockets.count == 1 }

        page.instance.wheel.giveBack()
        XCTAssertEqual(try page.boundary.frames.count, 0)
        await eventually("the frame is gone") { page.proxy.openSockets.isEmpty }
        try await page.assertClosed()
        XCTAssertEqual(count("accounts.example.net/frame"), 1, "it does not load again")
        XCTAssertEqual(count("accounts.example.net/in"), 1)
    }

    /// A page of the grant was on its way already. Its answer is held: what ran before it
    /// is over, and it loads.
    func testSocketOfAForeignPageEndsBeforeTheNextPageIsThere() async throws {
        page.proxy.serveSocket(socket)
        try await page.visitForeign(opensSocket)
        await eventually("the socket is open") { page.proxy.openSockets.count == 1 }
        page.proxy.serve("allowed.example.com/start?q=1", .init(body: "<!doctype html>next", held: true))
        try page.go("http://allowed.example.com/start?q=1#part")
        await eventually("it is on its way") { count("allowed.example.com/start?q=1") == 1 }

        page.instance.wheel.giveBack()
        let old = try await page.text("typeof old")
        XCTAssertEqual(old, "undefined", "the page that was shown still runs")
        await eventually("the socket is gone") { page.proxy.openSockets.isEmpty }
        await eventually("it is asked for again") { count("allowed.example.com/start?q=1") == 2 }
        page.proxy.release()
        await page.shown("http://allowed.example.com/start?q=1#part")
        let text = try await page.text("document.body.innerText")
        XCTAssertEqual(text, "next")
        XCTAssertNil(try page.boundary.closedURL)
        XCTAssertNil(page.instance.closed)
    }

    /// The end of the page is not a crash, which the second within a minute is not
    /// forgiven.
    func testClosingAgainAndAgainIsNoCrash() async throws {
        for _ in 0..<3 {
            try await page.visitForeign()
            page.instance.wheel.giveBack()
            try await page.assertClosed()
        }
        XCTAssertNil(page.instance.closed)
        XCTAssertEqual(page.instance.crashes, 0)
        XCTAssertEqual(count("accounts.example.net/in"), 3)
    }

    /// The page of the grant that takes its place leads to a foreign host by now: refused
    /// like any other of the agent's.
    func testPageThatRedirectsAfterTheReturnIsBlocked() async throws {
        page.proxy.serveSocket(socket)
        try await page.visitForeign()
        page.proxy.serve("allowed.example.com/start", .init(body: "", held: true))
        try page.go("http://allowed.example.com/start")
        await eventually("it is on its way") { count("allowed.example.com/start") == 1 }
        page.proxy.serve("allowed.example.com/start", .redirect("http://other.example.net/"))
        page.instance.wheel.giveBack()
        try await page.assertBlocked()
        page.assertNotContacted()
    }

    /// The blocked page was shown, or on its way, when the wheel went back.
    func testBlockedPageStaysBlocked() async throws {
        for isShown in [true, false] {
            page.instance.wheel.takeOver()
            try await page.show("/start")
            try page.go("http://127.0.0.1/")
            if isShown { try await page.assertBlocked("127.0.0.1") }
            page.instance.wheel.giveBack()
            try await page.assertBlocked("127.0.0.1")
        }
    }

    /// The owner filled in a form of the site the agent works on, which holds a frame of
    /// another: nothing ends.
    func testGrantedPageStaysAsItIs() async throws {
        page.proxy.serve("accounts.example.net/frame", .html("frame"))
        try await page.show("/start", "<input id=i><iframe src='http://accounts.example.net/frame'></iframe><script>var old = 1</script>")
        await eventually("the frame loads") { count("accounts.example.net/frame") == 1 }
        page.instance.wheel.takeOver()
        try await page.run("i.value = 'typed'")
        page.instance.wheel.giveBack()
        try await page.settle()
        let left = try await page.text("typeof old + i.value")
        XCTAssertEqual(left, "numbertyped")
        XCTAssertEqual(count("allowed.example.com/start"), 1)
        XCTAssertEqual(count("accounts.example.net/frame"), 1)
        XCTAssertEqual(try page.boundary.replacements, 0)
    }
}
