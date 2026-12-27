import AppKit
import WatchtowerTestSupport
import WebKit
import XCTest
@testable import WatchtowerDesktop

/// Sign-in windows (spec §5): opened by the owner's own press, over the page, closed by
/// removing their view, and out of every command's reach.
@MainActor
final class BrowserPopupTests: XCTestCase {
    private let clock = TowerTestClock()
    private var made: [BoundaryFixture] = []
    private var windows: [NSWindow] = []

    private static let foreign = BoundaryFixture.foreign
    nonisolated private static let window = "http://accounts.example.net/window"
    private static let secret = "<title>SECRET title</title><p>SECRET text</p>"

    override func tearDown() async throws {
        made.forEach { $0.end() }
        (made, windows) = ([], [])
    }

    /// The agent has opened `Fixtures/popup.html`: a button over the whole page that opens
    /// `window.next` in a new window.
    private func make(endPage: Selector? = nil) async throws -> BoundaryFixture {
        try WindowServerTestGate.skipIfAbsent()
        let page = try await BoundaryFixture(wheelClock: clock, endPage: endPage)
        made.append(page)
        windows.append(page.window())
        try await page.open("popup")
        return page
    }

    private func clicks(_ page: BoundaryFixture) -> Int { page.proxy.requests.filter { $0.contains("/clicked-") }.count }

    /// The owner presses the button, which opens `url` when there is one. Returns once the
    /// page has had the press: a window it asked for has had its answer then.
    private func ownerPresses(_ page: BoundaryFixture, opening url: String = "", line: UInt = #line) async throws {
        let before = clicks(page)
        try await page.run("window.next = '\(url)'")
        try page.click(in: XCTUnwrap(page.view.window))
        let facts = { self.pressFacts(page) }
        await eventually("the page had the press", line: line, facts: facts) { clicks(page) > before }
    }

    /// Where a press that never came got lost, for the log of a hung run: the page's own
    /// word follows in a line of its own, and stays out when the page answers nothing.
    private func pressFacts(_ page: BoundaryFixture) -> String {
        Task {
            let state = "JSON.stringify({ mouse: window.mouse, clicks: document.body.dataset.clicks, "
                + "shown: document.visibilityState, focus: document.hasFocus(), "
                + "asked: performance.getEntriesByType('resource').map(entry => entry.name) })"
            let answer = try? await page.text(state)
            NSLog("the page says: %@", answer ?? "an error")
        }
        return "loading: \(page.view.isLoading), wheel: \(page.instance.wheel.holder), requests: \(page.proxy.requests)"
    }

    /// The owner opens `url` in a window, which comes.
    private func ownerOpens(_ page: BoundaryFixture, _ url: String = window, line: UInt = #line) async throws -> BrowserPopup {
        let before = page.instance.popup
        try await ownerPresses(page, opening: url, line: line)
        await eventually("a window opened", line: line) { page.instance.popup.map { $0 !== before } ?? false }
        let popup = try XCTUnwrap(page.instance.popup, line: line)
        if url != "about:blank" {
            await eventually("\(url) is in the window", line: line) {
                popup.view.url?.absoluteString == url && !popup.view.isLoading
            }
        }
        return popup
    }

    /// Statements in the window, with the rights of a click as in the page.
    private func run(_ script: String, in view: WKWebView) async throws {
        try await withCheckedThrowingContinuation { (continuation: CheckedContinuation<Void, Error>) in
            view.evaluateJavaScript("{ \(script) }; 0") { _, error in
                if let error { continuation.resume(throwing: error) } else { continuation.resume() }
            }
        }
    }

    private func text(_ script: String, in view: WKWebView) async throws -> String {
        try await withCheckedThrowingContinuation { continuation in
            view.evaluateJavaScript("String(\(script))") { result, error in
                if let error { continuation.resume(throwing: error) } else { continuation.resume(returning: "\(result ?? "")") }
            }
        }
    }

    /// The window has had all it asked for so far: a later request of its own came.
    private func settle(_ view: WKWebView, _ page: BoundaryFixture, line: UInt = #line) async throws {
        let mark = "/mark-\(UUID().uuidString)"
        try await run("fetch('\(mark)').catch(() => {})", in: view)
        await eventually("the window still loads", line: line) { page.proxy.contacted(mark) }
    }

    // MARK: - Opening

    func testPopupReportsToItsOpener() async throws {
        let page = try await make()
        let windowCount = NSApp.windows.count
        page.proxy.serve(Self.foreign + "/window", .html("<script>opener.postMessage('signed in', '*'); window.close()</script>"))
        try await page.run("window.marker = 'the same'")
        try await ownerPresses(page, opening: Self.window)
        await eventually("the page heard from the window") { page.proxy.contacted("/heard-signed%20in") }
        await eventually("the window is gone") { page.instance.popup == nil }
        let kept = try await page.text("window.marker + ': ' + heard.join()")
        XCTAssertEqual(kept, "the same: signed in")
        XCTAssertEqual(page.view.url?.absoluteString, "http://allowed.example.com/popup")
        XCTAssertEqual(NSApp.windows.count, windowCount, "no window of macOS opened")
    }

    /// Only the owner's own press opens a window, and never one to a closed address.
    func testPopupOnlyFromTheOwnersGesture() async throws {
        let page = try await make()
        page.proxy.serve(Self.foreign + "/window", .html("Sign in"))
        let open = "window.open('\(Self.window)')"

        // A script of the page, with the owner's wheel and no press.
        page.instance.wheel.takeOver()
        try await page.run(open)
        XCTAssertNil(page.instance.popup, "a script")

        // A press older than the gesture's time.
        try await ownerPresses(page)
        page.space.now += BrowserBoundary.gestureWindow + 1
        try await page.run(open)
        XCTAssertNil(page.instance.popup, "an old press")

        // The agent's wheel, right after the owner's press.
        try await ownerPresses(page)
        page.instance.wheel.giveBack()
        try await page.run(open)
        XCTAssertNil(page.instance.popup, "the agent's wheel")

        // The agent's own click.
        _ = try await page.read()
        try await page.run("window.next = '\(Self.window)'")
        // The act is done; the window it led to was refused, as with any page.
        _ = try await page.act("o1")
        XCTAssertNil(page.instance.popup, "the agent's click")
        XCTAssertEqual(page.instance.wheel.holder, .agent)

        // A closed address, after the owner's own press.
        for closed in ["http://nas/x", "http://192.0.2.1/x"] {
            try await ownerPresses(page, opening: closed)
            XCTAssertNil(page.instance.popup, closed)
        }
        try await page.settle()
        page.assertNotContacted(Self.foreign)
        page.assertNotContacted(" nas")
        page.assertNotContacted("192.0.2.1")

        // The press that may.
        let popup = try await ownerOpens(page)
        XCTAssertEqual(popup.host, Self.foreign)
        XCTAssertEqual(page.view.url?.path(), "/popup")
    }

    /// Review Focus 2: a window that opens empty and is then sent on by the page's script.
    /// It has the rules of the page: what it loads from a closed address is never asked for.
    func testBlankPopupGoesOnlyToOpenAddresses() async throws {
        let page = try await make()
        page.proxy.serve(Self.foreign + "/window", .html(
            "<img src='http://printer.local/i.png'><script>fetch('http://192.0.2.1/f').catch(() => {})</script>Sign in"
        ))
        let popup = try await ownerOpens(page, "about:blank")
        try await page.run("signin.location = '\(Self.window)'")
        await eventually("the foreign page is in the window") {
            popup.view.url?.absoluteString == Self.window && !popup.view.isLoading
        }
        XCTAssertEqual(popup.host, Self.foreign)
        try await settle(popup.view, page)

        for (closed, host) in [("http://nas/x", "nas"), ("http://192.0.2.1/y", "192.0.2.1")] {
            try await page.run("signin.location = '\(closed)'")
            await eventually("the window shows the blocked page for \(host)") {
                popup.host == host && popup.view.url?.absoluteString == "about:blank" && !popup.view.isLoading
            }
            let name = try await text("document.getElementById('host').textContent", in: popup.view)
            XCTAssertEqual(name, host)
            let reason = try await text("document.querySelector('main p').textContent.trim()", in: popup.view)
            XCTAssertEqual(reason, BrowserBoundary.closedAddress)
        }
        XCTAssertTrue(page.instance.popup === popup)
        page.assertNotContacted("printer.local")
        page.assertNotContacted(" nas")
        page.assertNotContacted("192.0.2.1")
    }

    /// Where this WebKit cannot close a foreign page again, the window shows the blocked page.
    func testPopupShowsTheBlockedPageWhereSitesCannotBeClosed() async throws {
        let page = try await make(endPage: NSSelectorFromString("_notThere"))
        XCTAssertFalse(try page.boundary.canCloseSites)
        page.proxy.serve(Self.foreign + "/window", .html("Sign in"))
        let popup = try await ownerOpens(page, "about:blank")
        try await page.run("signin.location = '\(Self.window)'")
        await eventually("the window shows the blocked page") {
            popup.host == Self.foreign && popup.view.url?.absoluteString == "about:blank" && !popup.view.isLoading
        }
        let reason = try await text("document.querySelector('main p').textContent.trim()", in: popup.view)
        XCTAssertEqual(reason, BrowserBoundary.cannotClose)
        page.assertNotContacted(Self.foreign)
    }

    // MARK: - One at a time

    /// A window the window asks for at a closed address is never asked for and loads
    /// nothing: the window keeps its page.
    func testWindowOfThePopupGoesOnlyToOpenAddresses() async throws {
        let page = try await make()
        page.proxy.serve(Self.foreign + "/window", .html("Sign in"))
        let popup = try await ownerOpens(page)
        for closed in ["http://nas/x", "http://192.0.2.1/x", "http://printer.local/x"] {
            try await run("window.open('\(closed)')", in: popup.view)
        }
        // Straight to the delegate, as a WebKit that asks it before the policy would.
        for closed in ["http://nas/y", "http://192.0.2.1/y"] {
            let made = popup.webView(
                popup.view, createWebViewWith: popup.view.configuration,
                for: AskedWindow(try XCTUnwrap(URL(string: closed))), windowFeatures: WKWindowFeatures()
            )
            XCTAssertNil(made)
        }
        try await settle(popup.view, page)
        page.assertNotContacted(" nas")
        page.assertNotContacted("192.0.2.1")
        page.assertNotContacted("printer.local")
        XCTAssertEqual(popup.view.url?.absoluteString, Self.window)
        XCTAssertEqual(popup.host, Self.foreign)
        XCTAssertTrue(page.instance.popup === popup)
    }

    /// The address of the window is the page it shows, never the one on its way.
    func testPopupShowsTheCommittedAddress() async throws {
        let page = try await make()
        page.proxy.serve(Self.foreign + "/window", .html("Sign in"))
        page.proxy.serve(Self.foreign + "/next", .init(body: "next", held: true))
        let popup = try await ownerOpens(page)
        try await run("location.href = '/next'", in: popup.view)
        await eventually("the next page is on its way") { page.proxy.requests.contains("GET \(Self.foreign)/next") }
        await eventually("the view names the page on its way") {
            popup.view.url?.absoluteString == "http://accounts.example.net/next"
        }
        popup.webView(popup.view, didCommit: nil)
        popup.webView(popup.view, didFinish: nil)
        XCTAssertEqual(popup.shown?.absoluteString, Self.window)
        page.proxy.release()
        await eventually("the next page is shown") { popup.shown?.absoluteString == "http://accounts.example.net/next" }
    }

    /// F8: a second window replaces the first, whose late word changes nothing; a window
    /// that the window opens loads in it.
    func testReplacedPopupIsForgotten() async throws {
        let page = try await make()
        for path in ["/one", "/two", "/three"] { page.proxy.serve(Self.foreign + path, .html(path)) }
        let first = try await ownerOpens(page, "http://accounts.example.net/one")
        let second = try await ownerOpens(page, "http://accounts.example.net/two")
        XCTAssertFalse(first === second)
        XCTAssertTrue(page.instance.popup === second)
        await eventually("the first one is emptied") { first.view.url?.absoluteString == "about:blank" && !first.view.isLoading }

        first.webViewDidClose(first.view)
        first.webView(first.view, didFinish: nil)
        first.webViewWebContentProcessDidTerminate(first.view)
        XCTAssertTrue(page.instance.popup === second)
        XCTAssertEqual(second.host, Self.foreign)

        try await run("window.open('/three')", in: second.view)
        await eventually("it loads in the window") {
            second.view.url?.absoluteString == "http://accounts.example.net/three" && !second.view.isLoading
        }
        XCTAssertTrue(page.instance.popup === second)
        XCTAssertEqual(page.view.url?.path(), "/popup")
    }

    // MARK: - Ends

    /// F7: the window's own process goes, or the page's first crash: either closes the window.
    func testCrashClosesThePopup() async throws {
        let page = try await make()
        page.proxy.serve(Self.foreign + "/window", .html("Sign in"))
        let own = try await ownerOpens(page)
        own.webViewWebContentProcessDidTerminate(own.view)
        XCTAssertNil(page.instance.popup)
        XCTAssertEqual(page.instance.crashes, 0)

        _ = try await ownerOpens(page)
        page.instance.webContentProcessDidTerminate()
        XCTAssertNil(page.instance.popup, "the first crash")
        XCTAssertNil(page.instance.closed)
        await eventually("the page loads again") {
            page.proxy.requests.filter { $0 == "GET allowed.example.com/popup" }.count == 2
        }
    }

    private enum End: CaseIterable { case stop, off, quit, newGrant, window }

    /// F9: the window ends with the browser, and with a new grant.
    func testStopClosesThePopup() async throws {
        for end in End.allCases {
            let page = try await make()
            page.proxy.serve(Self.foreign + "/window", .html("Sign in"))
            let popup = try await ownerOpens(page)
            switch end {
            case .stop: await page.host.stopBrowser(page.key)
            case .off: page.instance.close(.init(.off, "the agent browser is off for this workbench"))
            case .quit: page.host.stop()
            case .newGrant: try await page.install([BoundaryFixture.allowed])
            case .window: page.instance.close(.init(.closed, "the window closed"))
            }
            XCTAssertNil(page.instance.popup, "\(end)")
            XCTAssertNil(popup.view.superview, "\(end)")
            // Emptied, or nothing at all once the page's process went with the browser.
            await eventually("the window is emptied after \(end)") {
                [nil, "about:blank"].contains(popup.view.url?.absoluteString) && !popup.view.isLoading
            }
        }
    }

    /// No time runs while a window is open; it runs again once the window is gone.
    func testNoAutoReturnWithAPopup() async throws {
        let page = try await make()
        page.proxy.serve(Self.foreign + "/window", .html("Sign in"))
        let popup = try await ownerOpens(page)
        XCTAssertTrue(page.instance.isOnForeignPage)
        await eventually("no time runs") { clock.sleeperCount == 0 }
        clock.advance(by: .seconds(121))
        XCTAssertEqual(page.instance.wheel.holder, .owner)
        XCTAssertTrue(page.instance.popup === popup)

        popup.close()
        XCTAssertNil(page.instance.popup)
        XCTAssertFalse(page.instance.isOnForeignPage)
        await eventually("the time runs") { clock.hasSleeper(at: .seconds(241)) }
    }

    /// The wheel comes back: the window goes first, then the foreign page.
    func testPopupClosesBeforeTheForeignPageWhenTheWheelReturns() async throws {
        let page = try await make()
        page.proxy.serve(Self.foreign + "/window", .html("Sign in"))
        _ = try await ownerOpens(page)
        page.proxy.serve(Self.foreign + "/in", .html("Sign in"))
        try page.go(BoundaryFixture.foreignPage)
        await page.shown(BoundaryFixture.foreignPage)
        let boundary = try page.boundary
        let seen = Seen()
        withObservationTracking { _ = page.instance.popup } onChange: {
            MainActor.assumeIsolated { (seen.popupWent, seen.hasForeignPage) = (true, boundary.isOnForeignPage) }
        }
        page.instance.wheel.giveBack()
        XCTAssertNil(page.instance.popup)
        XCTAssertTrue(seen.popupWent)
        XCTAssertTrue(seen.hasForeignPage, "the foreign page was still there when the window went")
        try await page.assertClosed()
    }

    @MainActor
    private final class Seen {
        var hasForeignPage = false
        var popupWent = false
    }

    // MARK: - Out of the agent's reach

    func testCommandsNeverSeeThePopup() async throws {
        let page = try await make()
        page.host.commands.signinAddress = { URL(string: "http://\($0)/popup") }
        let opened = try await page.command("login_open", ["host": BoundaryFixture.allowed, "ref": "ask:1"])
        XCTAssertNil(opened.error, opened.line)
        page.proxy.serve(Self.foreign + "/window", .html(Self.secret))
        _ = try await ownerOpens(page)

        let read = try await page.command("read", ["mode": "text"])
        XCTAssertNil(read.error, read.line)
        XCTAssertTrue(read.text("text").contains("Sign in with Example"), read.line)
        XCTAssertFalse(read.line.contains("SECRET"), read.line)
        for cmd in ["screenshot", "eval"] {
            let answer = try await page.command(cmd, cmd == "eval" ? ["js": "document.title"] : [:])
            XCTAssertEqual(answer.error?.code, .ownerWheel, answer.line)
            XCTAssertFalse(answer.line.contains("SECRET"), answer.line)
        }
    }

    /// Nothing is saved, nothing taken from the Mac, no camera.
    func testPopupRefusesDownloadsUploadsAndCapture() async throws {
        let page = try await make()
        page.proxy.serve(Self.foreign + "/window", .html("<a id=d download href='/saved'>x</a><input id=f type=file>"))
        page.proxy.serve(Self.foreign + "/att", .init(headers: ["Content-Disposition": "attachment; filename=a.html"], body: "x"))
        page.proxy.serve(Self.foreign + "/zip", .init(type: "application/zip", body: "PK"))
        let popup = try await ownerOpens(page)

        try await run("d.click()", in: popup.view)
        for path in ["/att", "/zip"] {
            try await run("location.href = '\(path)'", in: popup.view)
            await eventually("\(path) was answered") { page.proxy.contacted(path) && !popup.view.isLoading }
        }
        try await settle(popup.view, page)
        XCTAssertFalse(page.proxy.contacted("/saved"))
        XCTAssertEqual(popup.view.url?.absoluteString, Self.window)

        let refused = popup.refusals
        try await run("f.click()", in: popup.view)
        await eventually("the file was asked for and refused") { popup.refusals > refused }
        let files = try await text("f.files.length", in: popup.view)
        XCTAssertEqual(files, "0")

        XCTAssertTrue(popup.view.uiDelegate === popup)
        XCTAssertTrue(popup.view.navigationDelegate === popup)
        let decision = await withCheckedContinuation { continuation in
            popup.decideCapture { continuation.resume(returning: $0) }
        }
        XCTAssertEqual(decision, .deny)
    }
}

/// A window a page asks for, as WebKit hands it to `createWebViewWith`.
private final class AskedWindow: WKNavigationAction {
    private let asked: URLRequest

    init(_ url: URL) {
        asked = URLRequest(url: url)
        super.init()
    }

    override var request: URLRequest { asked }
    override var targetFrame: WKFrameInfo? { nil }
}
