import WebKit
import XCTest
@testable import WatchtowerDesktop

/// Once the wheel is back, no document, frame, worker or socket of a foreign page runs or
/// comes back, whatever a script did before: the routes past the page that is shown.
@MainActor
final class BrowserBoundaryRevivalTests: XCTestCase {
    private var page: BoundaryFixture!
    /// How often the boundary was asked about a download.
    private var downloads = 0

    private static let second = "second.example.org"
    private let login = "http://accounts.example.net"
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

    /// The page the owner goes to: a frame that keeps a socket. It may be kept by caches, too.
    private func openForeign(
        _ body: String = "<iframe src='/frame'></iframe>", pass: String = "the only pass", line: UInt = #line
    ) async throws -> WatchedSocket {
        serveForeign()
        let last = page.lastSocket
        try await page.visitForeign(body, line: line)
        return await page.socketOpens(after: last, pass, line: line)
    }

    private func serveForeign() {
        page.proxy.serveSocket("accounts.example.net/socket")
        page.proxy.serve("accounts.example.net/frame", .init(headers: ["Cache-Control": "max-age=600"], body: """
            <!doctype html><script>new WebSocket('ws://accounts.example.net/socket')</script>
            """))
        page.proxy.serve("accounts.example.net/worker.js", .init(type: "text/javascript", body: "new WebSocket('ws://accounts.example.net/socket')"))
    }

    private func foreignRequests() -> Int { page.proxy.requests.filter { $0.contains(BoundaryFixture.foreign) }.count }

    /// The foreign page did not come back, and nothing of it was asked for.
    private func assertStaysAway(requests: Int, line: UInt = #line) async throws {
        try await page.assertBlocked(BoundaryFixture.foreign, line: line)
        XCTAssertEqual(foreignRequests(), requests, line: line)
        XCTAssertEqual(page.proxy.openSockets, [], line: line)
    }

    // MARK: - History

    /// The foreign page is a step back from the page of the grant that is shown when the
    /// wheel returns.
    func testGoingBackToAForeignPageIsBlocked() async throws {
        for next in ["http://allowed.example.com/next", "http://second.example.org/next"] {
            let socket = try await openForeign(pass: next)
            try page.go(next)
            await page.shown(next)
            await page.socketEnds(socket)
            page.instance.wheel.giveBack()
            XCTAssertEqual(page.view.url?.absoluteString, next)
            let before = foreignRequests()
            XCTAssertEqual(page.view.backForwardList.backItem?.url.host(), BoundaryFixture.foreign)
            page.view.goBack()
            try await assertStaysAway(requests: before)
        }
    }

    /// The same a step forward, by the page's own script.
    func testGoingForwardToAForeignPageIsBlocked() async throws {
        try await page.show("/first")
        let socket = try await openForeign()
        page.view.goBack()
        await page.shown("http://allowed.example.com/first")
        await page.socketEnds(socket)
        page.instance.wheel.giveBack()
        XCTAssertEqual(page.view.backForwardList.forwardItem?.url.host(), BoundaryFixture.foreign)
        let before = foreignRequests()
        try await page.run("history.forward()")
        try await assertStaysAway(requests: before)
    }

    /// The history is a page of the grant, then two foreign ones, and the wheel returns on
    /// the second. The owner's Back brings him to the first; the page's own does not.
    func testOnlyTheOwnersBackReachesAForeignPage() async throws {
        page.proxy.serve("accounts.example.net/two", .html("two"))
        try await page.show("/a")
        try await page.visitForeign("one")
        try page.go("http://accounts.example.net/two")
        await page.shown("http://accounts.example.net/two")
        page.instance.wheel.giveBack()
        try await page.assertClosed()

        let panel = BrowserPanelModel(key: page.key, host: page.host)
        XCTAssertTrue(panel.canGoBack)
        panel.back()
        XCTAssertEqual(page.instance.wheel.holder, .owner)
        await page.shown(BoundaryFixture.foreignPage)

        page.instance.wheel.giveBack()
        try await page.assertClosed()
        let before = foreignRequests()
        try await page.show("/b", "<a id=a>x</a>")
        XCTAssertEqual(page.instance.wheel.holder, .agent)
        try await page.run("history.back()")
        await eventually("it left the page") { page.view.url?.path() != "/b" && !page.view.isLoading }
        XCTAssertNotEqual(page.view.url?.host(), BoundaryFixture.foreign)
        XCTAssertEqual(foreignRequests(), before)
    }

    // MARK: - Other pages and workers

    /// A page of the grant on its way does not keep the foreign one that is shown.
    func testPageOnItsWayDoesNotKeepTheOldOne() async throws {
        for next in ["allowed.example.com/next", "second.example.org/next"] {
            let socket = try await openForeign(pass: next)
            page.proxy.serve(next, .init(body: "<!doctype html>next", held: true))
            let asked = page.proxy.requests.count
            try page.go("http://" + next)
            await eventually("it is on its way") { page.proxy.requests.dropFirst(asked).contains("GET " + next) }
            // First: a request after the release must not be held.
            page.proxy.serve(next, .html("next"))
            page.giveBack()
            await page.socketEnds(socket)
            page.proxy.release()
            await page.shown("http://" + next)
            XCTAssertEqual(page.proxy.openSockets, [])
            // Asked, then loaded again once when the foreign page was closed.
            XCTAssertEqual(page.proxy.requests.dropFirst(asked).filter { $0 == "GET " + next }.count, 2, "\(page.proxy.log)")
        }
    }

    func testWorkerEnds() async throws { try await assertWorkerEnds("<script>new Worker('/worker.js')</script>") }

    func testWorkerFromABlobEnds() async throws {
        try await assertWorkerEnds(
            "<script>new Worker(URL.createObjectURL(new Blob([\"new WebSocket('ws://accounts.example.net/socket')\"])))</script>"
        )
    }

    private func assertWorkerEnds(_ body: String, line: UInt = #line) async throws {
        let socket = try await openForeign(body, line: line)
        page.giveBack()
        await page.socketEnds(socket, line: line)
        try await page.assertClosed(line: line)
        try await page.show("/start", line: line)
        try await page.settle(line: line)
        XCTAssertEqual(page.proxy.openSockets, [], line: line)
    }

    /// A newer grant and a close end it too.
    func testNewGrantAndCloseEndTheForeignPage() async throws {
        let first = try await openForeign(pass: "a newer grant")
        page.steps.append(("a newer grant came", .now))
        try await page.install([BoundaryFixture.allowed])
        await page.pageSocketsEnd(first)

        let second = try await openForeign(pass: "a close")
        page.steps.append(("the browser was closed", .now))
        page.instance.close(.init(.closed, "stop"))
        await page.pageSocketsEnd(second)
    }

    /// A page too busy to leave does not keep its worker.
    func testBusyPageEndsHoweverTheTurnDoes() async throws {
        // Once the socket is open the page asks for /busy and waits for the answer,
        // then loops, all in one turn: from that request on it handles nothing.
        let busy = """
            <script>const w = new Worker(URL.createObjectURL(new Blob([
                "new WebSocket('ws://accounts.example.net/socket').onopen = () => postMessage(1)"])))
            w.onmessage = () => { const x = new XMLHttpRequest(); x.open('GET', '/busy', false); x.send(); for (;;) {} }</script>
            """
        for ends in ["wheel", "grant", "close"] {
            serveForeign()
            page.proxy.serve("accounts.example.net/in", .html(busy))
            page.instance.wheel.takeOver()
            let (asked, last) = (page.proxy.requests.count, page.lastSocket)
            try page.go(BoundaryFixture.foreignPage)
            await eventually("the page is busy") { page.proxy.requests.dropFirst(asked).contains("GET accounts.example.net/busy") }
            let socket = await page.socketOpens(after: last, ends)
            let old = page.view
            page.steps.append(("it ends by \(ends)", .now))
            switch ends {
            case "wheel": page.instance.wheel.giveBack()
            case "grant": try await page.install([BoundaryFixture.allowed])
            default: page.instance.close(.init(.closed, "stop"))
            }
            await page.pageSocketsEnd(socket)
            withExtendedLifetime(old) {}
        }
    }

    // MARK: - The agent's load

    /// What the old page does meanwhile does not make the load the page's own.
    func testOldPageDoesNotTakeOverTheAgentsLoad() async throws {
        page.proxy.serve("allowed.example.com/r", .init(status: 302, headers: ["Location": login + "/entry"], held: true))
        page.proxy.serve("accounts.example.net/entry", .html("sign in"))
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
            let entered = page.proxy.requests.dropFirst(asked).contains("GET accounts.example.net/entry")
            XCTAssertFalse(entered, script)
            XCTAssertNotEqual(page.view.url?.host(), "accounts.example.net", script)
            // Refused as the agent's, unless WebKit had given it up before the answer.
            let blocked = try page.boundary.blockedURL?.host()
            if goesOn || !isGivenUp || blocked != nil { XCTAssertEqual(blocked, "accounts.example.net", script) }
            let outcome = blocked != nil ? "refused" : isGivenUp ? "given up by WebKit" : "lost"
            print("The agent's load was \(outcome), at \(address ?? "nothing") before its answer, after: \(script)")
        }
        isDone = true
    }
}
