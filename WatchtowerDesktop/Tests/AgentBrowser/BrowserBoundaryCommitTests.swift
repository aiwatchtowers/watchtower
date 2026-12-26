import WebKit
import XCTest
@testable import WatchtowerDesktop

/// Stands before the boundary as the delegate of the view, and hands everything on.
@MainActor
private final class DelegateInFront: NSObject, WKNavigationDelegate {
    /// What names the page that a commit is about, at the moment the app hears of it.
    struct Commit: Equatable {
        var view: String?, entry: String?, engine: String?
    }

    private let boundary: BrowserBoundary
    /// The answer of the main page was let through and WebKit knows it.
    var onAnswer: ((URL) -> Void)?
    private(set) var commits: [Commit] = []

    func clear() { commits = [] }

    init(_ boundary: BrowserBoundary) { self.boundary = boundary }

    override func responds(to selector: Selector?) -> Bool { super.responds(to: selector) || boundary.responds(to: selector) }

    override func forwardingTarget(for selector: Selector?) -> Any? { boundary.responds(to: selector) ? boundary : nil }

    func webView(
        _ webView: WKWebView,
        decidePolicyFor navigationResponse: WKNavigationResponse,
        decisionHandler: @escaping @MainActor (WKNavigationResponsePolicy) -> Void
    ) {
        boundary.webView(webView, decidePolicyFor: navigationResponse) { [self] policy in
            decisionHandler(policy)
            // WebKit cannot tell of the commit while this holds the main thread.
            if navigationResponse.isForMainFrame, let url = navigationResponse.response.url { onAnswer?(url) }
        }
    }

    func webView(_ webView: WKWebView, didCommit navigation: WKNavigation?) {
        let engine = webView.responds(to: NSSelectorFromString("_committedURL")) ? webView.value(forKey: "_committedURL") as? URL : nil
        let commit = Commit(
            view: webView.url?.absoluteString,
            entry: webView.backForwardList.currentItem?.url.absoluteString,
            engine: engine?.absoluteString
        )
        commits.append(commit)
        boundary.webView(webView, didCommit: navigation)
    }
}

/// The page that commits is not always the one the view names: another may be asked for
/// between WebKit's commit and the moment the app hears of it (spec 3.1).
@MainActor
final class BrowserBoundaryCommitTests: XCTestCase {
    private var page: BoundaryFixture!
    private var front: DelegateInFront!

    private let foreign = BoundaryFixture.foreignPage
    private let granted = "http://allowed.example.com/next"
    /// Tells the proxy that the page is there, and keeps a socket in a frame.
    private let body = "<iframe src='/frame'></iframe><script>fetch('/ran')</script>"

    override func setUp() async throws {
        page = try await BoundaryFixture()
        front = DelegateInFront(try page.boundary)
        page.view.navigationDelegate = front
        page.proxy.serveSocket("accounts.example.net/socket")
        page.proxy.serve("accounts.example.net/frame", .html("<script>new WebSocket('ws://accounts.example.net/socket')</script>"))
        page.proxy.serve("accounts.example.net/in", .html(body))
        // The view's first empty page may commit late; it is done with here.
        try await page.show("/home")
    }

    override func tearDown() async throws {
        page.end()
        (page, front) = (nil, nil)
    }

    private func count(_ request: String) -> Int { page.proxy.requests.filter { $0 == request }.count }

    /// The owner goes to `first`, which leads to `host`; when the page of `host` is there
    /// and the app has not heard of it, he does `next`.
    private func commitLate(_ first: String, host: String = BoundaryFixture.foreign, next: @escaping () throws -> Void) async throws {
        let committed = try page.boundary.loads.committed
        // Each pass waits for its own page: an earlier pass asked for the same address.
        let ran = "GET \(host)/ran"
        let seen = count(ran)
        var failure: Error?
        front.onAnswer = { [page, front] url in
            guard let page, url.host() == host else { return }
            front?.onAnswer = nil
            XCTAssertTrue(page.proxy.block(until: ran, seen: seen), "the page is not there")
            XCTAssertEqual(page.proxy.requests.filter { $0 == ran }.count, seen + 1, "an earlier pass's page stood in for this one")
            XCTAssertEqual(try? page.boundary.loads.committed, committed, "the app has heard of it already")
            do { try next() } catch { failure = error }
        }
        page.instance.wheel.takeOver()
        try page.go(first)
        await eventually("the page has committed") { (try? page.boundary.loads.committed) ?? 0 > committed }
        if let failure { throw failure }
    }

    private func assertForeignEnds(_ socket: WatchedSocket, line: UInt = #line) async throws {
        XCTAssertTrue(try page.boundary.isOnForeignPage, "the timer may return the wheel", line: line)
        let old = try XCTUnwrap(socket.process, line: line)
        page.giveBack()
        XCTAssertFalse(try page.boundary.isOnForeignPage, line: line)
        await page.socketEnds(socket, line: line)
        await eventually("the page's process is gone", line: line) { !BoundaryFixture.isAlive(old) }
    }

    // MARK: - The foreign page commits after the granted one was asked for

    /// The view names the granted page, and WebKit drops that load without a word: measured
    /// on macOS 27, the view's address then goes back. The wheel ends the foreign page.
    func testForeignPageThatCommitsAfterAGrantedOneWasTyped() async throws {
        try await commitLate(foreign) { [self] in try page.go(granted) }
        XCTAssertEqual(front.commits.last, .init(view: granted, entry: foreign, engine: foreign))
        let socket = await page.socketOpens(after: 0)
        try await assertForeignEnds(socket)
        try await page.assertClosed()
    }

    /// The granted address has nothing to show, so the foreign page stays until the wheel
    /// returns, and then it ends.
    func testForeignPageEndsWhenTheGrantedOneHasNoContent() async throws {
        page.proxy.serve("allowed.example.com/next", .init(status: 204))
        page.instance.wheel.takeOver()
        try page.go(foreign)
        let socket = await page.socketOpens(after: 0)
        await page.shown(foreign)
        try page.go(granted)
        await eventually("it has answered nothing") { count("GET allowed.example.com/next") == 1 && !page.view.isLoading }
        try await assertForeignEnds(socket)
        try await page.assertClosed()
    }

    /// A granted address leads to the foreign page.
    func testForeignPageBehindARedirect() async throws {
        page.proxy.serve("allowed.example.com/away", .redirect(foreign))
        try await commitLate("http://allowed.example.com/away") { [self] in try page.go(granted) }
        try await assertForeignEnds(await page.socketOpens(after: 0))
    }

    /// The owner clicks a link to the granted page in the page that is still shown.
    func testForeignPageThatCommitsAroundAClick() async throws {
        try await page.show("/start", "<a href='/next' style='position:fixed;inset:0'>next</a>")
        let window = page.window()
        defer { window.contentView = nil }
        try await commitLate(foreign) { [self] in try page.click(in: window) }
        let socket = await page.socketOpens(after: 0)
        page.giveBack()
        await page.socketEnds(socket)
        await eventually("the page's process is gone") { socket.process.map { !BoundaryFixture.isAlive($0) } ?? true }
    }

    // MARK: - The granted page commits

    /// A foreign address leads to a page of the grant, and another of the grant is asked
    /// for: nothing foreign is shown and nothing ends.
    func testGrantedPageBehindAForeignRedirectStays() async throws {
        page.proxy.serve("accounts.example.net/back", .redirect("http://allowed.example.com/start"))
        page.proxy.serve("allowed.example.com/start", .html("<script>var old = 1; fetch('/ran')</script>"))
        try await commitLate("http://accounts.example.net/back", host: BoundaryFixture.allowed) { [self] in try page.go(granted) }
        XCTAssertFalse(try page.boundary.isOnForeignPage)
        page.giveBack()
        XCTAssertEqual(try page.boundary.replacements, 0)
        XCTAssertNil(try page.boundary.closedURL)
    }

    /// The foreign page is asked for when a granted one commits: it counts as on its way,
    /// whatever WebKit makes of it, and does not come after the wheel has returned.
    func testForeignPageAskedForAsAGrantedOneCommits() async throws {
        page.proxy.serve("allowed.example.com/start", .html("<script>var old = 1; fetch('/ran')</script>"))
        try await commitLate("http://allowed.example.com/start", host: BoundaryFixture.allowed) { [self] in try page.go(foreign) }
        XCTAssertEqual(front.commits.last, .init(view: foreign, entry: "http://allowed.example.com/start", engine: "http://allowed.example.com/start"))
        XCTAssertFalse(try page.boundary.isOnForeignPage)
        page.giveBack()
        // Closed if WebKit still had it on its way; dropped otherwise, as measured.
        await eventually("it has ended") { !page.view.isLoading }
        let closed = try page.boundary.closedURL
        XCTAssertNotEqual(page.view.url?.host(), BoundaryFixture.foreign)
        XCTAssertTrue(closed != nil || count("GET accounts.example.net/in") == 0, "\(page.proxy.log)")
        XCTAssertFalse(try page.boundary.isOnForeignPage)
    }

    /// Opened for the owner, but by the time it commits it could not be closed again: the
    /// blocked page takes its place though he has the wheel.
    func testPageThatMayNotStayIsBlocked() async throws {
        let preferences = page.view.configuration.preferences
        try await commitLate(foreign) { BrowserLockdown.setKeepsPages(true, in: preferences) }
        try await page.assertBlocked(BoundaryFixture.foreign)
        XCTAssertEqual(page.instance.wheel.holder, .owner)
        XCTAssertFalse(try page.boundary.isOnForeignPage)
        XCTAssertNil(page.instance.closed)
        let reason = try await page.blockedReason()
        XCTAssertEqual(reason, BrowserBoundary.cannotClose)
        await eventually("nothing of it is left") { page.proxy.openSockets.isEmpty }
    }

    /// What WebKit names at a commit. The entry of the history and the engine's own word
    /// are of the page that committed; the view's address is of the one asked for.
    func testWhatNamesThePageThatCommitted() async throws {
        page.proxy.serve("allowed.example.com/away", .redirect(foreign))
        for first in [foreign, "http://allowed.example.com/away"] {
            try await commitLate(first) { [self] in try page.go(granted) }
            XCTAssertTrue(front.commits.contains(.init(view: granted, entry: foreign, engine: foreign)), "\(front.commits)")
            front.clear()
            try await page.show("/start")
        }
        // Without a second load all three are the same.
        try await page.run("location.replace('/replaced')")
        await page.shown("http://allowed.example.com/replaced")
        page.view.reload()
        await eventually("it is loaded again") { count("GET allowed.example.com/replaced") == 2 && !page.view.isLoading }
        try await page.visitForeign("one")
        page.view.goBack()
        await page.shown("http://allowed.example.com/replaced")
        try await page.run("history.pushState({}, '', '/pushed')")
        page.view.reload()
        await eventually("it is loaded there") { count("GET allowed.example.com/pushed") == 1 && !page.view.isLoading }
        try await page.run("location.href = 'about:blank'")
        await page.shown("about:blank")
        for commit in front.commits where commit.view != granted {
            XCTAssertEqual(commit.engine, commit.view)
            XCTAssertEqual(commit.entry, commit.view)
        }
        // The app's own page leaves the history as it was.
        try await page.show("/start")
        try page.go("http://127.0.0.1/")
        try await page.assertBlocked("127.0.0.1")
        XCTAssertEqual(front.commits.last, .init(view: "about:blank", entry: "http://allowed.example.com/start", engine: "about:blank"))
    }
}
