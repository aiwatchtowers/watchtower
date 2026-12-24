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
        page?.end()
        page = nil
    }

    private func count(_ request: String) -> Int { page.proxy.requests.filter { $0 == "GET " + request }.count }

    /// The frame of the foreign page, and what runs in it, ends before the call returns.
    func testFrameOfAForeignPageEnds() async throws {
        page.proxy.serveSocket(socket)
        page.proxy.serve("accounts.example.net/frame", .html(opensSocket))
        try await page.visitForeign("start<iframe src='/frame'></iframe>")
        let socket = await page.socketOpens(after: 0)

        page.giveBack()
        XCTAssertEqual(try page.boundary.frames.count, 0)
        await page.pageSocketsEnd(socket)
        try await page.assertClosed()
        XCTAssertEqual(count("accounts.example.net/frame"), 1, "it does not load again")
        XCTAssertEqual(count("accounts.example.net/in"), 1)
    }

    /// A page of the grant was on its way already. Its answer is held: what ran before it
    /// is over, and it loads.
    func testSocketOfAForeignPageEndsBeforeTheNextPageIsThere() async throws {
        page.proxy.serveSocket(socket)
        try await page.visitForeign(opensSocket)
        let socket = await page.socketOpens(after: 0)
        page.proxy.serve("allowed.example.com/start?q=1", .init(body: "<!doctype html>next", held: true))
        try page.go("http://allowed.example.com/start?q=1#part")
        await eventually("it is on its way") { count("allowed.example.com/start?q=1") == 1 }

        page.giveBack()
        let old = try await page.text("typeof old")
        XCTAssertEqual(old, "undefined", "the page that was shown still runs")
        await page.socketEnds(socket)
        await eventually("it is asked for again") { count("allowed.example.com/start?q=1") == 2 }
        page.proxy.release()
        await page.shown("http://allowed.example.com/start?q=1#part")
        let text = try await page.text("document.body.innerText")
        XCTAssertEqual(text, "next")
        XCTAssertNil(try page.boundary.closedURL)
        XCTAssertNil(page.instance.closed)
    }

    /// A form that the foreign page sends to a granted host is not sent again, and no other
    /// request takes its place, in the page or in a window of its own.
    func testFormOnItsWayIsNotSentAgain() async throws {
        for target in ["_self", "_blank"] {
            let form = "allowed.example.com/form\(target)"
            page.proxy.serve(form, .init(body: "<!doctype html>done", held: true))
            try await page.visitForeign("<form id=f method=post target=\(target) action='http://\(form)'><input name=a value=1></form>")
            // A window opens over the page only under the owner's own press.
            try page.boundary.ownerGestureAt = page.space.now
            try await page.run("f.submit()")
            await eventually("the form is on its way, \(target)") { page.proxy.requests.contains("POST " + form) }
            page.giveBack()
            try await page.assertClosed()
            page.proxy.release()
            // What it may still ask for has had its time.
            try await page.show("/start")
            try await page.settle()
            XCTAssertEqual(page.proxy.requests.filter { $0.hasSuffix(form) }, ["POST " + form], target)
        }
    }

    /// The foreign page went to an empty one, which is still its own: a socket or a frame
    /// in it ends as well.
    func testEmptyPageOfAForeignOneEnds() async throws {
        page.proxy.serveSocket(socket)
        page.proxy.serve("accounts.example.net/frame", .html(opensSocket))
        let frame = "const f = document.createElement('iframe'); f.src = 'http://accounts.example.net/frame'; document.body.append(f)"
        for script in ["window.old = new WebSocket('ws://accounts.example.net/socket')", frame] {
            let last = page.lastSocket
            try await page.visitForeign()
            try await page.run("location.href = 'about:blank'")
            await page.shown("about:blank")
            try await page.run(script)
            let socket = await page.socketOpens(after: last, script)
            page.giveBack()
            await page.socketEnds(socket)
            try await page.assertClosed()
        }
    }

    /// Back from a foreign site to an empty page a granted one had opened: measured on
    /// macOS 27, WebKit keeps the empty page in the foreign site's process, so it is
    /// still the foreign page's, and the wheel's return closes it.
    func testBlankPageReachedByBackFromAForeignOneStaysForeign() async throws {
        page.proxy.serveSocket(socket)
        page.proxy.serve("accounts.example.net/frame", .html("frame"))
        try await page.show("/start")
        try await page.run("location.href = 'about:blank'")
        await page.shown("about:blank")
        let last = page.lastSocket
        try await page.visitForeign(opensSocket + "<iframe src='/frame'></iframe>")
        let socket = await page.socketOpens(after: last)
        let foreign = page.webProcess
        page.view.goBack()
        await page.shown("about:blank")
        await eventually("back is done") { !page.view.isLoading }
        XCTAssertEqual(page.webProcess, foreign, "the empty page runs in the foreign site's process")
        XCTAssertTrue(try page.boundary.isOnForeignPage)
        page.giveBack()
        await page.socketEnds(socket)
        try await page.assertClosed()
    }

    /// The blocked page took the place of the foreign one: it stays, and nothing of the
    /// other is left.
    func testBlockedPageAfterAForeignOneStays() async throws {
        page.proxy.serveSocket(socket)
        try await page.visitForeign(opensSocket)
        let socket = await page.socketOpens(after: 0)
        try page.go("http://127.0.0.1/")
        try await page.assertBlocked("127.0.0.1")
        page.giveBack()
        await page.socketEnds(socket)
        try await page.assertBlocked("127.0.0.1")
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
