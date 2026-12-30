import AppKit
import WebKit
import XCTest
@testable import WatchtowerDesktop

/// A browser of a real host with the real boundary, whose whole network is a
/// `BrowserProxy`.
@MainActor
final class BoundaryFixture {
    let space: BrowserWorkspace
    let proxy: BrowserProxy
    let host: BrowserHost
    let client: BrowserTestClient
    let instance: BrowserInstance
    let key: BrowserKey
    /// What the test did to end a page, for the message about a socket that stays.
    var steps: [(what: String, at: ContinuousClock.Instant)] = []

    static let allowed = "allowed.example.com"
    static let other = "other.example.net"
    /// A public site outside the grant, where the owner goes with his wheel.
    static let foreign = "accounts.example.net"
    static let foreignPage = "http://accounts.example.net/in"

    /// With a grant on `domains`; none when empty. `compile` stands before the
    /// rules of the boundary; `redirect` takes the place of WebKit's own word, `endPage`
    /// of its private way to end a page.
    init(
        _ domains: [String] = [allowed],
        chat: Bool = false,
        connect run: Int64? = nil,
        agent: String? = nil,
        wheelClock: any Clock<Duration> = ContinuousClock(),
        placement: BrowserPlacement? = nil,
        cookies: String = "",
        compile: (@MainActor (String, [String]) async throws -> Void)? = nil,
        redirect: ((WKNavigationAction) -> BrowserBoundary.Redirect)? = nil,
        endPage: Selector? = nil
    ) async throws {
        space = try BrowserWorkspace()
        proxy = try BrowserProxy()
        let proxy = proxy
        await ending("the proxy's start") { await proxy.start() }
        let space = space
        host = space.host {
            $0.makeDataStore = { proxy.dataStore() }
            $0.wheelClock = wheelClock
            $0.placement = placement
            guard compile != nil || redirect != nil || endPage != nil else { return }
            $0.makeBoundary = { instance in
                BrowserBoundary(instance: instance, compile: { id, domains in
                    try await compile?(id, domains)
                    return try await BrowserRules.compile(id, domains)
                }, redirect: redirect ?? { $0.redirect }, endPage: endPage ?? BrowserBoundary.endPage)
            }
        }
        try host.start()
        let host = host
        await ending("the host's start") { await host.started() }
        if let run {
            key = .connect(run)
            client = try await space.connectClient(run, on: host, agent: agent)
        } else if chat {
            let id = try space.chat()
            key = .chat(id)
            client = try await space.client(key, cwd: space.ownFolder(chat: id))
        } else {
            key = .session(space.session)
            client = try await space.client()
        }
        _ = try await client.ensure()
        instance = try XCTUnwrap(host.instance(for: key))
        if !domains.isEmpty {
            let refusal = try await install(domains, cookies: cookies).error
            XCTAssertNil(refusal)
        }
    }

    func end() {
        host.stop()
        proxy.stop()
    }

    var boundary: BrowserBoundary {
        get throws { try XCTUnwrap(instance.boundary as? BrowserBoundary) }
    }

    var view: WKWebView { instance.webView }

    @discardableResult
    func install(_ domains: [String], cookies: String = "", also: String = "") async throws -> BrowserWire.Response {
        let id = try space.grant(key, instance: instance.id.uuidString, granted: domains).id
        return try await client.call("install_grant", args: #"{"grant_id":\#(id)\#(also),"cookies":[\#(cookies)]}"#)
    }

    static func url(_ text: String) throws -> URL { try XCTUnwrap(URL(string: text)) }

    func go(_ url: String) throws { try boundary.load(Self.url(url)) }

    /// Puts the view in a window, which is never on the screen, and clicks in it.
    /// Media and "leave this page?" need that.
    func window() -> NSWindow {
        let window = NSWindow(contentRect: view.frame, styleMask: [.titled], backing: .buffered, defer: false)
        window.isReleasedWhenClosed = false
        window.contentView = view
        return window
    }

    func click(in window: NSWindow) throws {
        for type in [NSEvent.EventType.leftMouseDown, .leftMouseUp] {
            let event = try XCTUnwrap(NSEvent.mouseEvent(
                with: type, location: NSPoint(x: 300, y: 300), modifierFlags: [], timestamp: ProcessInfo.processInfo.systemUptime,
                windowNumber: window.windowNumber, context: nil, eventNumber: 0, clickCount: 1, pressure: 1
            ))
            if type == .leftMouseDown { view.mouseDown(with: event) } else { view.mouseUp(with: event) }
        }
    }

    /// Opens a page of the proxy and waits until it has loaded.
    func show(_ path: String, _ body: String = "", file: StaticString = #filePath, line: UInt = #line) async throws {
        proxy.serve(Self.allowed + path, .html(body))
        try go("http://\(Self.allowed)\(path)")
        await shown("http://\(Self.allowed)\(path)", file: file, line: line)
    }

    func shown(_ url: String, file: StaticString = #filePath, line: UInt = #line) async {
        await eventually("\(url) is shown, not \(view.url?.absoluteString ?? "nothing")", file: file, line: line) {
            view.url?.absoluteString == url && !view.isLoading
        }
    }

    /// The main frame ended as the blocked page, which names `host`.
    func assertBlocked(_ host: String = other, file: StaticString = #filePath, line: UInt = #line) async throws {
        await eventually("the page is blocked", file: file, line: line) {
            (try? boundary.blockedURL) != nil && !view.isLoading && view.url?.absoluteString == "about:blank"
        }
        let name = try await text("document.getElementById('host') ? document.getElementById('host').textContent : ''")
        XCTAssertEqual(name, host, file: file, line: line)
    }

    // MARK: - Pages of other sites

    /// The owner takes the wheel and goes to the foreign page.
    func visitForeign(_ body: String = "Sign in", file: StaticString = #filePath, line: UInt = #line) async throws {
        proxy.serve(Self.foreign + "/in", .html(body))
        instance.wheel.takeOver()
        try go(Self.foreignPage)
        await shown(Self.foreignPage, file: file, line: line)
    }

    /// The owner takes the wheel and goes to the foreign page, whose answer is held.
    func startForeign(file: StaticString = #filePath, line: UInt = #line) async throws {
        proxy.serve(Self.foreign + "/in", .init(body: "Sign in", held: true))
        let before = foreignRequests
        instance.wheel.takeOver()
        try go(Self.foreignPage)
        await eventually("the foreign page is on its way", file: file, line: line) { foreignRequests > before }
    }

    /// Asked for, not only connected to: an answer that is held waits from here on.
    private var foreignRequests: Int { proxy.requests.filter { $0 == "GET " + Self.foreign + "/in" }.count }

    /// The agent opens a sign-in, which the site sends on to the foreign page. The owner
    /// touches nothing.
    func signinSentToForeign(_ body: String = "Sign in", held: Bool = false, line: UInt = #line) async throws {
        host.commands.signinAddress = { URL(string: "http://\($0)/") }
        proxy.serve(Self.allowed + "/", .redirect(Self.foreignPage))
        proxy.serve(Self.foreign + "/in", .init(body: body, held: held))
        let before = foreignRequests
        let ref = if case .connect = key { key.wire } else { "ask:1" }
        let answer = try await command("login_open", ["host": Self.allowed, "ref": ref])
        // A refused sign-in shows no page: waiting for one would hang the run.
        if let error = answer.error { throw error }
        if held {
            await eventually("the foreign page is on its way", line: line) { foreignRequests > before }
        } else {
            await shown(Self.foreignPage, line: line)
        }
        XCTAssertEqual(instance.wheel.holder, .agent, line: line)
    }

    /// What a script left in the page asks for `path` again and again. A sign-in opens,
    /// the same page is loaded anew and nothing asks any more.
    func assertSigninEnds(_ path: String, line: UInt = #line) async throws {
        let committed = try boundary.loads.committed
        let opened = try await command("login_open", ["host": Self.allowed, "ref": "ask:1"])
        XCTAssertNil(opened.error, opened.line, line: line)
        await eventually("the page is loaded anew", line: line) {
            (try? boundary.loads.committed) ?? 0 > committed && !view.isLoading
        }
        let count = { self.proxy.requests.filter { $0.hasSuffix(path) }.count }
        // What was under way when the page ended may still arrive before the new one.
        let before = count()
        try await settle()
        XCTAssertEqual(count(), before, "the page before still runs", line: line)
        XCTAssertFalse(try boundary.scriptRan, line: line)
    }

    /// The foreign page was closed, and the view says so.
    func assertClosed(agent: String = "The agent", file: StaticString = #filePath, line: UInt = #line) async throws {
        await eventually("the page is closed, not \(view.url?.absoluteString ?? "nothing")", file: file, line: line) {
            (try? boundary.closedURL) != nil && !view.isLoading && view.url?.absoluteString == "about:blank"
        }
        let said = try await text("document.getElementById('closed') ? document.getElementById('closed').textContent.trim() : ''")
        let domains = try XCTUnwrap(instance.grant?.domains).joined(separator: ", ")
        let expected = "This page is closed. \(agent) works only on \(domains), "
            + "so accounts.example.net was closed when you gave the browser back."
        XCTAssertEqual(said, expected, file: file, line: line)
        XCTAssertEqual(try boundary.closedURL?.host(), Self.foreign, file: file, line: line)
    }

    /// Why the blocked page says it is blocked.
    func blockedReason() async throws -> String { try await text("document.querySelector('main p').textContent.trim()") }

    /// A script in the page, with the rights of a click when `byClick`.
    @discardableResult
    func text(_ script: String) async throws -> String {
        String(describing: try await evaluate("String(\(script))") ?? "")
    }

    /// Runs statements in the page and does not wait for what they cause.
    func run(_ script: String) async throws {
        _ = try await evaluate("{ \(script) }; 0")
    }

    /// A page that never answers fails the test and does not hang it.
    private func evaluate(_ script: String) async throws -> Any? {
        try await withCheckedThrowingContinuation { continuation in
            var waiting: CheckedContinuation<Any?, Error>? = continuation
            let limit = Task {
                guard (try? await Task.sleep(for: .seconds(30))) != nil else { return }
                waiting?.resume(throwing: BrowserWire.Failure(.failed, "the page did not answer the test's script"))
                waiting = nil
            }
            view.evaluateJavaScript(script) { result, error in
                limit.cancel()
                if let error { waiting?.resume(throwing: error) } else { waiting?.resume(returning: result) }
                waiting = nil
            }
        }
    }

    /// Follows a link to a new window. (`window.open` from a script of the app does
    /// not get as far as the boundary.)
    func popup(_ url: String) async throws {
        try await run("const a = document.createElement('a'); a.target = '_blank'; a.href = '\(url)'; document.body.append(a); a.click()")
    }

    /// What the page asked for has had its time: a later request of the same page
    /// has come and gone.
    func settle(file: StaticString = #filePath, line: UInt = #line) async throws {
        let mark = "/mark-\(UUID().uuidString)"
        try await run("window.mark = 'is on its way'; fetch('\(mark)').then(() => mark = 'ended', error => mark = String(error))")
        let facts = {
            """
            the view is at \(self.view.url?.absoluteString ?? "nothing"), loading: \(self.view.isLoading), \
            blocked: \((try? self.boundary.blockedURL)?.absoluteString ?? "no"); \(self.proxy.log.suffix(8))
            """
        }
        await eventually("the page still loads", file: file, line: line, facts: facts) { proxy.contacted(mark) }
        try await Task.sleep(for: .milliseconds(200))
    }

    func assertNotContacted(_ host: String = other, file: StaticString = #filePath, line: UInt = #line) {
        XCTAssertFalse(proxy.contacted(host), "\(proxy.log)", file: file, line: line)
    }
}

/// Who asks no longer matters to `load`: the wheel says who may go where. Two guards of
/// BROWSER-02 still name the owner, and stay word for word. Both have no grant, where
/// nothing loads for anybody.
extension BrowserBoundary {
    enum Asker { case owner }

    func load(_ url: URL, for _: Asker) { load(url) }
}
