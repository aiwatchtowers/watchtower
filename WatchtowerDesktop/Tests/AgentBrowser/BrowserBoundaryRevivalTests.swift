import WebKit
import XCTest
@testable import WatchtowerDesktop

/// Once a sign-in is closed, no document, frame, worker or socket of its hosts
/// that began while it was open runs or comes back, whatever a script did before:
/// the routes past the page that is shown.
@MainActor
final class BrowserBoundaryRevivalTests: XCTestCase {
    private var page: BoundaryFixture!
    /// How often the boundary was asked about a download.
    private var downloads = 0

    private static let second = "second.example.org"
    private let login = "http://login.example.net"
    private let start = "http://allowed.example.com/start"

    /// The page is where the app has it while nobody looks, and not hidden to WebKit.
    override func setUp() async throws {
        downloads = 0
        let redirect: (WKNavigationAction) -> BrowserBoundary.Redirect = { [weak self] in
            if $0.shouldPerformDownload { self?.downloads += 1 }
            return $0.redirect
        }
        page = try await BoundaryFixture([BoundaryFixture.allowed, Self.second], placement: BrowserPlacement(), redirect: redirect)
    }

    override func tearDown() async throws {
        page?.end()
        page?.instance.placement?.helper?.orderOut(nil)
        page = nil
    }

    /// The frame counts in the page that holds it, and keeps a socket. It may be
    /// kept by caches, too.
    private func openSignin() async throws {
        page.proxy.serveSocket("login.example.net/socket")
        page.proxy.serve("login.example.net/frame", .init(headers: ["Cache-Control": "max-age=600"], body: """
            <!doctype html><script>setInterval(() => parent.postMessage(1, '*'), 20)
            new WebSocket('ws://login.example.net/socket')</script>
            """))
        page.proxy.serve("login.example.net/worker.js", .init(type: "text/javascript", body: "new WebSocket('ws://login.example.net/socket')"))
        page.proxy.serve("login.example.net/works", .html("<script>new Worker('/worker.js')</script>"))
        try await page.boundary.allowSignin(host: "login.example.net")
        try await page.boundary.setSigninOpen(true)
    }

    private let counter = """
        <script>var ticks = 0, kept = 'no'; onmessage = () => ticks++; onpageshow = e => { if (e.persisted) kept = 'yes' }</script>
        """

    private var framed: String { counter + "<iframe src='\(login)/frame'></iframe>" }

    private func frameRequests() -> Int { page.proxy.requests.filter { $0 == "GET login.example.net/frame" }.count }

    private func socketOpens(line: UInt = #line) async {
        await eventually("the socket is open", line: line) { page.proxy.openSockets.count == 1 }
    }

    private func socketEnds(line: UInt = #line) async {
        await eventually("the socket is gone", line: line) { page.proxy.openSockets.isEmpty }
    }

    /// In the page shown now no frame counts, and none was asked for since.
    private func assertFrameIsDead(requests: Int, line: UInt = #line) async throws {
        try await page.settle(line: line)
        let state = try await page.text("kept + ticks")
        XCTAssertEqual(state, "no0", line: line)
        XCTAssertEqual(frameRequests(), requests, line: line)
        XCTAssertEqual(page.proxy.openSockets, [], line: line)
    }

    // MARK: - A page without a web address

    private let addFrame = """
        window.ticks = 0; onmessage = () => ticks++;
        const f = document.createElement('iframe'); f.src = 'http://login.example.net/frame'; document.body.append(f)
        """
    private let addSocket = "window.ticks = 0; new WebSocket('ws://login.example.net/socket')"

    private func endsWithTheSignin(_ script: String, line: UInt = #line) async throws {
        try await page.run(script)
        await socketOpens(line: line)
        try await page.boundary.setSigninOpen(false)
        await socketEnds(line: line)
        await eventually("a page is there", line: line) { !page.view.isLoading && page.view.url?.absoluteString == "about:blank" }
        let ticks = try await page.text("typeof ticks")
        XCTAssertEqual(ticks, "undefined", "the page that was shown still runs", line: line)
        try await page.boundary.setSigninOpen(true)
    }

    func testEmptyPageEnds() async throws {
        try await openSignin()
        for script in [addFrame, addSocket] {
            // The page a new browser starts with, then one a script went to.
            try await endsWithTheSignin(script)
            XCTAssertNil(try page.boundary.blockedURL)
            try await page.show("/start")
            try await page.run("location.href = 'about:blank'")
            await page.shown("about:blank")
        }
    }

    func testBlockedPageEndsAndIsShownAgain() async throws {
        try await openSignin()
        for script in [addFrame, addSocket] {
            try page.go("http://other.example.net/")
            try await page.assertBlocked()
            try await endsWithTheSignin(script)
            try await page.assertBlocked()
        }
    }

    // MARK: - History

    func testGoingBackRevivesNoFrame() async throws {
        for next in ["http://allowed.example.com/next", "http://second.example.org/next"] {
            try await openSignin()
            try await page.show("/start", framed)
            await socketOpens()
            page.proxy.serve(String(next.dropFirst(7)), .html(counter))
            try page.go(next)
            await page.shown(next)
            try await page.boundary.setSigninOpen(false)
            await page.shown(next)
            await socketEnds()
            let before = frameRequests()
            // Past the entry of the page that was loaded again, if it has one.
            for _ in 0..<3 where page.view.url?.absoluteString != start {
                page.view.goBack()
                await eventually("it went back") { !page.view.isLoading }
            }
            await page.shown(start)
            try await assertFrameIsDead(requests: before)
        }
    }

    /// The page shown is loaded again as a new entry, so WebKit drops those after
    /// it: no step forward is left to the framed page.
    func testCloseLeavesNoForwardEntryToTheFramedPage() async throws {
        try await openSignin()
        try await page.show("/first", counter)
        try await page.show("/start", framed)
        await socketOpens()
        page.view.goBack()
        await page.shown("http://allowed.example.com/first")
        XCTAssertEqual(page.view.backForwardList.forwardItem?.url.absoluteString, start, "there is one before the close")
        try await page.boundary.setSigninOpen(false)
        await page.shown("http://allowed.example.com/first")
        XCTAssertFalse(page.view.canGoForward)
        XCTAssertEqual(page.view.backForwardList.forwardList.map(\.url), [])
        try await assertFrameIsDead(requests: frameRequests())
    }

    /// The framed page was left for another before the close; its entry is reached
    /// by a step forward, from the page before it.
    func testGoingForwardToTheFramedPageRevivesNoFrame() async throws {
        try await openSignin()
        try await page.show("/first", counter)
        try await page.show("/start", framed)
        await socketOpens()
        let framedEntry = try XCTUnwrap(page.view.backForwardList.currentItem)
        try await page.show("/next", counter)
        try await page.boundary.setSigninOpen(false)
        await page.shown("http://allowed.example.com/next")
        let before = frameRequests()

        let first = try XCTUnwrap(page.view.backForwardList.backList.first { $0.url.path() == "/first" })
        page.view.go(to: first)
        await page.shown("http://allowed.example.com/first")
        XCTAssertTrue(page.view.canGoForward)
        XCTAssertTrue(page.view.backForwardList.forwardItem === framedEntry, "the next step is the framed page as it was left")
        page.view.goForward()
        await page.shown(start)
        XCTAssertTrue(page.view.backForwardList.currentItem === framedEntry)
        try await assertFrameIsDead(requests: before)
    }

    /// The sign-in page itself, a step back.
    func testGoingBackToASigninPageIsBlocked() async throws {
        try await openSignin()
        try page.boundary.load(BoundaryFixture.url(login + "/frame"), for: .owner)
        await page.shown(login + "/frame")
        try await page.show("/start", counter)
        try await page.boundary.setSigninOpen(false)
        await page.shown(start)
        let before = frameRequests()
        for _ in 0..<3 where try page.boundary.blockedURL == nil {
            page.view.goBack()
            await eventually("it went back") { !page.view.isLoading }
        }
        try await page.assertBlocked("login.example.net")
        XCTAssertEqual(frameRequests(), before)
        XCTAssertEqual(page.proxy.openSockets, [])
    }

    // MARK: - Other pages and workers

    /// The page that is shown and the one on its way end both.
    func testPageOnItsWayDoesNotKeepTheOldOne() async throws {
        for next in ["allowed.example.com/next", "second.example.org/next"] {
            try await openSignin()
            try await page.show("/start", framed)
            await socketOpens()
            page.proxy.serve(next, .init(body: "<!doctype html>" + counter, held: true))
            try page.go("http://" + next)
            await eventually("it is on its way") { page.proxy.requests.contains("GET " + next) }
            try await page.boundary.setSigninOpen(false)
            await socketEnds()
            // First: a request after the release must not be held.
            page.proxy.serve(next, .html(counter))
            page.proxy.release()
            await eventually("a page is there") { !page.view.isLoading }
            XCTAssertEqual(page.proxy.openSockets, [])
        }
    }

    func testWorkersEnd() async throws {
        try await openSignin()
        let blob = "<script>new Worker(URL.createObjectURL(new Blob([\"new WebSocket('ws://login.example.net/socket')\"])))</script>"
        for body in ["<iframe src='\(login)/works'></iframe>", blob] {
            try await page.show("/start", body)
            await socketOpens()
            try await page.boundary.setSigninOpen(false)
            await socketEnds()
            await page.shown(start)
            try await page.settle()
            XCTAssertEqual(page.proxy.openSockets, [])
            try await page.boundary.setSigninOpen(true)
        }
    }

    /// A newer grant and a close withdraw the sign-in too.
    func testNewGrantAndCloseEndTheFrame() async throws {
        try await openSignin()
        try await page.show("/start", framed)
        await socketOpens()
        try await page.install([BoundaryFixture.allowed])
        await socketEnds()

        try await openSignin()
        try await page.show("/start", framed)
        await socketOpens()
        page.instance.close(.init(.closed, "stop"))
        await socketEnds()
    }

    /// A page too busy to leave does not keep its worker.
    func testBusyPageEndsHoweverTheSigninDoes() async throws {
        // Once the socket is open the page asks for /busy and waits for the answer,
        // then loops, all in one turn: from that request on it handles nothing.
        let busy = """
            <script>const w = new Worker(URL.createObjectURL(new Blob([
                "new WebSocket('ws://login.example.net/socket').onopen = () => postMessage(1)"])))
            w.onmessage = () => { const x = new XMLHttpRequest(); x.open('GET', '/busy', false); x.send(); for (;;) {} }</script>
            """
        for ends in ["wheel", "grant", "close"] {
            try await openSignin()
            page.proxy.serve("allowed.example.com/start", .html(busy))
            let asked = page.proxy.requests.count
            try page.go(start)
            await eventually("the page is busy") { page.proxy.requests.dropFirst(asked).contains("GET allowed.example.com/busy") }
            await socketOpens()
            let old = page.view
            page.proxy.serve("allowed.example.com/start", .html("start"))
            switch ends {
            case "wheel": try await page.boundary.setSigninOpen(false)
            case "grant": try await page.install([BoundaryFixture.allowed])
            default: page.instance.close(.init(.closed, "stop"))
            }
            await eventually("the socket is gone after \(ends)") { page.proxy.openSockets.isEmpty }
            withExtendedLifetime(old) {}
        }
    }

    /// With pages kept for going back no sign-in opens.
    func testNoSigninOpensWhilePagesAreKept() async throws {
        let preferences = page.view.configuration.preferences
        XCTAssertFalse(BrowserLockdown.keepsPages(preferences))
        XCTAssertTrue(BrowserLockdown.keepsPages(preferences, getter: NSSelectorFromString("_notThere")), "it does not tell")
        BrowserLockdown.setKeepsPages(true, in: preferences)
        XCTAssertTrue(BrowserLockdown.keepsPages(preferences))
        try await page.boundary.allowSignin(host: "login.example.net")
        do {
            try await page.boundary.setSigninOpen(true)
            XCTFail("it opened")
        } catch { XCTAssertEqual((error as? BrowserWire.Failure)?.code, .failed) }
        XCTAssertFalse(try page.boundary.signinOpen)
    }

    // MARK: - The agent's load

    /// What the old page does meanwhile does not make the load the page's own.
    func testOldPageDoesNotTakeOverTheAgentsLoad() async throws {
        try await openSignin()
        page.proxy.serve("allowed.example.com/r", .init(status: 302, headers: ["Location": login + "/entry"], held: true))
        page.proxy.serve("login.example.net/entry", .html("sign in"))
        // What the page does, what shows that it has happened, and whether the load must go
        // on. Measured: for a "#" WebKit gave it up on macOS 26 and 27; for the download it
        // did not on 27, and on CI's 26 the log points to it.
        var isDownloadBeside = false
        if #available(macOS 27, *) { isDownloadBeside = true }
        let moves = [
            (script: "const a = document.createElement('a'); a.href = '/file'; a.download = 'f'; document.body.append(a); "
                + "a.onclick = () => { done = 'clicked' }; a.click()", done: "clicked /start", goesOn: isDownloadBeside),
            (script: "location.hash = 'x'; done = 'moved'", done: "moved /start#x", goesOn: false),
            (script: "onpopstate = () => { done = 'went back' }; history.pushState({}, '', '#y'); history.back()",
             done: "went back /start", goesOn: true)
        ]
        // A step that is slow but ends in its time is only seen here.
        var steps: [String] = []
        var last = ContinuousClock.now
        func step(_ name: String) {
            steps.append("\(name) \(last.duration(to: .now).formatted(.units(allowed: [.milliseconds])))")
            last = .now
        }
        var isDone = false
        defer {
            // Also when a step threw.
            if !isDone || testRun?.totalFailureCount != 0 { XCTFail("the steps took: \(steps.joined(separator: ", "))") }
        }
        for (script, done, goesOn) in moves {
            try await page.show("/start")
            step("show")
            let asked = page.proxy.requests.count
            try page.go("http://allowed.example.com/r")
            await eventually("it is asked for") { page.proxy.requests.dropFirst(asked).contains("GET allowed.example.com/r") }
            step("ask")
            let (failures, downloadsBefore) = (try page.boundary.loads.failures, downloads)
            // Asked of the page itself, where a new one knows no `done`. A request would not
            // do: on CI's macOS 26 all of the old page's fail from `history.back()` on, while
            // it still answers scripts. Why is not known.
            try await page.run("window.done = 'not yet'; \(script)")
            step("run \(script)")
            let state = "window.done + ' ' + location.pathname + location.hash"
            let isHash = script.contains("hash")
            // The old page. WebKit loads a page of http anew when its "#" changes, by itself
            // and at any time: then the new one at that address, which the proxy was asked for.
            func isOld(_ seen: String) -> Bool {
                seen == done || isHash && seen == "undefined /start#x"
                    && page.proxy.requests.dropFirst(asked).contains("GET allowed.example.com/start")
            }
            var seen = ""
            for _ in 0..<500 where !isOld(seen) {
                seen = try await page.text(state)
                if !isOld(seen) { try await Task.sleep(for: .milliseconds(10)) }
            }
            XCTAssertTrue(isOld(seen), "\(seen), not \(done): \(script)")
            if script.contains("download") {
                await eventually("the boundary is asked about the download") { downloads > downloadsBefore }
            }
            step("its effect")
            try await Task.sleep(for: .milliseconds(200))
            seen = try await page.text(state)
            XCTAssertTrue(isOld(seen), "the old page is gone: \(seen), not \(done): \(script)")
            // Before the answer comes: the view has the old page's address again, or it has
            // the load's still and the load was cancelled.
            let old = start + (isHash ? "#x" : "")
            let (address, loads) = (page.view.url?.absoluteString, try page.boundary.loads)
            let isCancelled = loads.failures > failures && (loads.failure as? NSError)?.code == NSURLErrorCancelled
            let isGivenUp = address == old || address == "http://allowed.example.com/r" && isCancelled
            page.proxy.release()
            await eventually("it has ended") { !page.view.isLoading }
            step("end")
            try await Task.sleep(for: .milliseconds(200))
            let entered = page.proxy.requests.dropFirst(asked).contains("GET login.example.net/entry")
            XCTAssertFalse(entered, script)
            XCTAssertNotEqual(page.view.url?.host(), "login.example.net", script)
            // Refused as the agent's, unless WebKit had given it up before the answer.
            let blocked = try page.boundary.blockedURL?.host()
            if goesOn || !isGivenUp || blocked != nil { XCTAssertEqual(blocked, "login.example.net", script) }
            let outcome = blocked != nil ? "refused" : isGivenUp ? "given up by WebKit" : "lost"
            print("The agent's load was \(outcome), at \(address ?? "nothing") before its answer, after: \(script)")
        }
        isDone = true
    }
}
